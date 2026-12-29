package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/safewrite"
)

// ─────────────────────────────────────────────────────────────────────────────
// Named session checkpoints — snapshot+restore a full session (messages, model,
// provider, cwd) by a human-friendly label. This is additive on top of the
// existing CheckpointManager (which tracks point-in-time message/file state for
// rollback): named checkpoints persist a complete, self-contained session so it
// can be resumed later with `reflect resume <name>`.
// ─────────────────────────────────────────────────────────────────────────────

// NamedCheckpoint is the durable on-disk record of a labeled session snapshot.
type NamedCheckpoint struct {
	Name      string    `json:"name"`
	Session   *Session  `json:"session"`
	CreatedAt time.Time `json:"created_at"`
}

// namedCheckpointsDir is where labeled session snapshots live.
func namedCheckpointsDir() string {
	return filepath.Join(sessionsDir(), "checkpoints")
}

// sanitizeLabel reproduces the legacy filename. Distinct labels can share this
// stem, so it is only a lookup hint for existing records.
func sanitizeLabel(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "checkpoint"
	}
	return out
}

func namedCheckpointPath(name string) string {
	// The dot in the prefix separates new files from every legacy stem.
	// A fixed-length digest preserves case, punctuation and Unicode even on
	// filesystems that fold case or normalize filenames.
	id := sha256.Sum256([]byte(strings.TrimSpace(name)))
	return filepath.Join(namedCheckpointsDir(), fmt.Sprintf("v2.%x.json", id))
}

// locateNamedCheckpoint returns the exact matching record and its path, or
// the path for a new record. Re-saving a legacy label updates it in place so
// an older copy cannot reappear after deletion.
func locateNamedCheckpoint(name string) (string, *NamedCheckpoint, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) {
		return "", nil, fmt.Errorf("invalid checkpoint name")
	}
	target := namedCheckpointPath(name)
	paths := []string{target}
	if old := sanitizeLabel(name) + ".json"; len(old) <= 255 && filepath.IsLocal(old) {
		paths = append(paths, filepath.Join(namedCheckpointsDir(), old))
	}
	for _, path := range paths {
		data, err := os.ReadFile(path) // #nosec G304 -- both filenames use bounded, single-component stems
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("read checkpoint: %w", err)
		}
		var cp NamedCheckpoint
		if err := json.Unmarshal(data, &cp); err != nil {
			return "", nil, fmt.Errorf("parse checkpoint %q: %w", name, err)
		}
		if cp.Name == name {
			return path, &cp, nil
		}
		if path == target {
			return "", nil, fmt.Errorf("stored checkpoint label does not match %q", name)
		}
	}
	return target, nil, nil
}

// SaveNamedCheckpoint snapshots a full session under a human-friendly label,
// persisting it atomically. Saving with an existing label overwrites it. The
// session is deep-copied via JSON round-trip so later mutations to the live
// session do not affect the snapshot.
func SaveNamedCheckpoint(name string, s *Session) (*NamedCheckpoint, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("checkpoint name must not be empty")
	}
	if s == nil {
		return nil, fmt.Errorf("cannot checkpoint a nil session")
	}

	// Deep copy the session so the snapshot is immutable.
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("marshal session: %w", err)
	}
	var snap Session
	if unmarshalErr := json.Unmarshal(raw, &snap); unmarshalErr != nil {
		return nil, fmt.Errorf("copy session: %w", unmarshalErr)
	}

	cp := &NamedCheckpoint{
		Name:      strings.TrimSpace(name),
		Session:   &snap,
		CreatedAt: time.Now(),
	}

	dir := namedCheckpointsDir()
	if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
		return nil, fmt.Errorf("create checkpoints directory: %w", mkErr)
	}

	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal checkpoint: %w", err)
	}

	target, _, err := locateNamedCheckpoint(name)
	if err != nil {
		return nil, err
	}
	// safewrite replaces the hand-rolled tmp+rename dance with the hardened
	// atomic writer (same 0600 mode, plus symlink refusal and fsync).
	if err := safewrite.WriteFile(target, data); err != nil {
		return nil, fmt.Errorf("write checkpoint: %w", err)
	}
	return cp, nil
}

// LoadNamedCheckpoint restores a previously saved labeled session snapshot.
func LoadNamedCheckpoint(name string) (*NamedCheckpoint, error) {
	_, cp, err := locateNamedCheckpoint(name)
	if err != nil {
		return nil, err
	}
	if cp == nil {
		return nil, fmt.Errorf("checkpoint %q not found", name)
	}
	return cp, nil
}

// DeleteNamedCheckpoint removes a labeled session snapshot.
func DeleteNamedCheckpoint(name string) error {
	path, cp, err := locateNamedCheckpoint(name)
	if err != nil {
		return err
	}
	if cp == nil {
		return fmt.Errorf("checkpoint %q not found", name)
	}
	return os.Remove(path)
}

// ListNamedCheckpoints returns all labeled session snapshots, newest first.
func ListNamedCheckpoints() ([]*NamedCheckpoint, error) {
	dir := namedCheckpointsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*NamedCheckpoint
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- path built from internal named-checkpoints dir + directory entry name from os.ReadDir
		if err != nil {
			continue
		}
		var cp NamedCheckpoint
		if err := json.Unmarshal(data, &cp); err != nil {
			continue
		}
		if e.Name() != filepath.Base(namedCheckpointPath(cp.Name)) && e.Name() != sanitizeLabel(cp.Name)+".json" {
			continue
		}
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}
