// Package extensionconsent records the user-approved capability set of each
// extension (plugin, file hook, MCP server) and gates loading on it.
//
// When an extension's capability set (tools, commands, env keys, …) no longer
// matches the hash the user last approved, loading is refused until consent is
// renewed: a Prompter, when the host provides one (interactive hosts), is
// asked first; in headless/exec contexts with no prompter the gate fails
// closed unless policy explicitly allows new capabilities
// (REFLECT_EXTENSION_CONSENT=allow-new).
//
// Consent moments that already exist in Reflect record the approved hash
// explicitly: `reflect plugin activate` (installed.go SetInstalledEnabled),
// `reflect trust add` for project hooks. Loaders for extensions that were
// already consented through those older mechanisms (user-scope placement,
// folder trust, prior activation state) pass Policy.BaselineNew so the first
// observation after this feature lands records the baseline instead of
// breaking existing installs; any later change is gated.
package extensionconsent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// EnvMode is the policy env var read by ModeFromEnv.
const EnvMode = "REFLECT_EXTENSION_CONSENT"

// Mode controls how the gate treats new/changed capability sets.
type Mode string

const (
	// ModeEnforce prompts when a prompter is available, otherwise denies.
	ModeEnforce Mode = "enforce"
	// ModeAllowNew approves new/changed capability sets without prompting
	// (headless CI opt-in).
	ModeAllowNew Mode = "allow-new"
	// ModeOff disables consent checks entirely (escape hatch).
	ModeOff Mode = "off"
)

// ModeFromEnv resolves REFLECT_EXTENSION_CONSENT (default enforce).
func ModeFromEnv() Mode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvMode))) {
	case "allow-new", "allownew", "allow_new":
		return ModeAllowNew
	case "off", "disable", "disabled", "0":
		return ModeOff
	default:
		return ModeEnforce
	}
}

// ErrConsentRequired is returned when a new/changed capability set has no
// approval and no prompter/policy allows it (fail-closed headless deny).
var ErrConsentRequired = errors.New("extension consent required: capability set changed or never approved")

// ErrConsentDenied is returned when the user/prompter rejects a new/changed
// capability set.
var ErrConsentDenied = errors.New("extension consent denied")

// Status is the result of comparing a capability set with the stored record.
type Status string

const (
	StatusApproved Status = "approved" // stored hash matches
	StatusChanged  Status = "changed"  // stored hash exists but differs
	StatusNew      Status = "new"      // no stored record
)

// Record is the persisted approval for one extension. Only the capability
// hash is stored — never capability values (which may contain secrets).
type Record struct {
	Hash       string    `json:"hash"`
	ApprovedAt time.Time `json:"approved_at"`
}

// Request describes a consent decision a Prompter is asked to make.
type Request struct {
	ID           string
	Capabilities []string
	CurrentHash  string
	StoredHash   string // empty for StatusNew
	Changed      bool
}

// Prompter asks the user to approve a new/changed capability set. Returning
// false denies. A nil Prompter means the host has no interactive channel.
type Prompter func(ctx context.Context, req Request) (bool, error)

// defaultPrompter is the host-installed interactive prompter consulted by
// Ensure when a Policy carries none. It exists because extension loaders
// (plugin runtime, file hooks, settings MCP) reach the consent gate without
// a caller-supplied prompt channel; the interactive TUI host installs one
// for the lifetime of a chat session and clears it on exit, and the ACP
// host installs one (bridging to session/request_permission) for the
// lifetime of its Serve loop. Headless hosts (exec, print, daemon) never
// install one, so the gate stays fail-closed there. The holder indirection
// lets a nil Prompter be stored and cleared through atomic.Pointer.
type prompterHolder struct{ p Prompter }

var defaultPrompter atomic.Pointer[prompterHolder]

// SetDefaultPrompter installs (or, with nil, clears) the process-wide
// prompter used when Policy.Prompter is nil. Only interactive hosts (the
// TUI, the ACP server for its serving lifetime) should install one, and
// only for the duration of the interactive session.
func SetDefaultPrompter(p Prompter) {
	if p == nil {
		defaultPrompter.Store(nil)
		return
	}
	defaultPrompter.Store(&prompterHolder{p: p})
}

// DefaultPrompter returns the process-wide prompter, or nil when the host
// has no interactive channel installed.
func DefaultPrompter() Prompter {
	h := defaultPrompter.Load()
	if h == nil {
		return nil
	}
	return h.p
}

// Policy controls Ensure.
type Policy struct {
	// Prompter, when non-nil, is consulted for changed sets (and for new
	// sets without BaselineNew). When nil, the process-wide default
	// prompter (see SetDefaultPrompter) is consulted instead.
	Prompter Prompter
	// BaselineNew records a first-seen capability set without prompting.
	// Callers pass this only for extensions already consented through an
	// existing mechanism (activation state, folder trust, user-scope
	// config placement) — the migration baseline. It never applies to a
	// changed set.
	BaselineNew bool
	// Mode overrides ModeFromEnv when non-empty.
	Mode Mode
}

// Hash is the canonical capability-set hash: trimmed, sorted, de-duplicated
// lines joined and SHA-256 hashed.
func Hash(capabilities []string) string {
	seen := make(map[string]struct{}, len(capabilities))
	lines := make([]string, 0, len(capabilities))
	for _, c := range capabilities {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		lines = append(lines, c)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

type storeFile struct {
	Version    int               `json:"version"`
	Extensions map[string]Record `json:"extensions"`
}

// Store persists approved capability hashes under Reflect user state.
type Store struct {
	mu   sync.Mutex
	path string
}

// DefaultPath returns the consent store path under Reflect state.
func DefaultPath() string {
	return filepath.Join(storage.StateDir(), "extension-consent.json")
}

// Open returns a Store at path (empty means DefaultPath).
func Open(path string) *Store {
	if path == "" {
		path = DefaultPath()
	}
	return &Store{path: path}
}

func (s *Store) loadLocked() (storeFile, error) {
	data, err := os.ReadFile(s.path) // #nosec G304 -- path is Reflect's own state-dir consent store
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storeFile{Version: 1, Extensions: map[string]Record{}}, nil
		}
		return storeFile{}, err
	}
	var f storeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return storeFile{}, fmt.Errorf("extension consent store: %w", err)
	}
	if f.Extensions == nil {
		f.Extensions = map[string]Record{}
	}
	return f, nil
}

func (s *Store) saveLocked(f storeFile) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600) // #nosec G306 -- consent hashes are per-user state, 0600
}

// Check compares capabilities with the stored record for id.
func (s *Store) Check(id string, capabilities []string) (Status, Record, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return "", Record{}, "", err
	}
	current := Hash(capabilities)
	rec, ok := f.Extensions[id]
	if !ok {
		return StatusNew, Record{}, current, nil
	}
	if rec.Hash == current {
		return StatusApproved, rec, current, nil
	}
	return StatusChanged, rec, current, nil
}

// Approve records capabilities as the approved set for id.
func (s *Store) Approve(id string, capabilities []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	f.Extensions[id] = Record{Hash: Hash(capabilities), ApprovedAt: time.Now().UTC()}
	return s.saveLocked(f)
}

// Revoke removes any stored approval for id.
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	delete(f.Extensions, id)
	return s.saveLocked(f)
}

// List returns a copy of all stored records.
func (s *Store) List() (map[string]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make(map[string]Record, len(f.Extensions))
	for k, v := range f.Extensions {
		out[k] = v
	}
	return out, nil
}

// Ensure gates loading extension id with the given capabilities:
//
//   - approved (hash match): allow.
//   - new with BaselineNew: persist baseline and allow (migration path for
//     extensions consented before this store existed). This never prompts:
//     a first-seen baseline is not a capability change.
//   - changed/new (without BaselineNew) with a Prompter (policy-supplied or
//     the process-wide default): ask; allow persists the new hash, deny
//     returns ErrConsentDenied (stored hash unchanged).
//   - changed/new with ModeAllowNew: persist and allow (policy opt-in).
//   - otherwise: fail closed with ErrConsentRequired.
//
// ModeOff (env or policy) skips checks without writing.
func (s *Store) Ensure(ctx context.Context, id string, capabilities []string, policy Policy) error {
	mode := policy.Mode
	if mode == "" {
		mode = ModeFromEnv()
	}
	if mode == ModeOff {
		return nil
	}
	status, rec, current, err := s.Check(id, capabilities)
	if err != nil {
		return err
	}
	if status == StatusApproved {
		return nil
	}
	if status == StatusNew && policy.BaselineNew {
		return s.Approve(id, capabilities)
	}
	prompter := policy.Prompter
	if prompter == nil {
		prompter = DefaultPrompter()
	}
	if prompter != nil {
		ok, perr := prompter(ctx, Request{
			ID:           id,
			Capabilities: append([]string(nil), capabilities...),
			CurrentHash:  current,
			StoredHash:   rec.Hash,
			Changed:      status == StatusChanged,
		})
		if perr != nil {
			return fmt.Errorf("%w: %w", ErrConsentDenied, perr)
		}
		if !ok {
			return ErrConsentDenied
		}
		return s.Approve(id, capabilities)
	}
	if mode == ModeAllowNew {
		return s.Approve(id, capabilities)
	}
	slog.Warn("extension load blocked pending consent", "extension", id, "status", string(status),
		"hint", "re-approve via the extension's activation/trust flow, or set REFLECT_EXTENSION_CONSENT=allow-new to approve declaratively")
	return fmt.Errorf("%w: %s (status %s; run the extension activation/trust command or set %s=allow-new)", ErrConsentRequired, id, status, EnvMode)
}

// DefaultEnsure gates with the default store.
func DefaultEnsure(ctx context.Context, id string, capabilities []string, policy Policy) error {
	return Open("").Ensure(ctx, id, capabilities, policy)
}

// DefaultApprove records approval in the default store.
func DefaultApprove(id string, capabilities []string) error {
	return Open("").Approve(id, capabilities)
}
