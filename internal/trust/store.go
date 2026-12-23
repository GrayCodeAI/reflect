// Package trust implements folder trust for project automation (Year 0 PACK-03).
//
// Untrusted project directories must not load project-scoped hooks, MCP servers,
// LSP configs, or plugins. User-global state under the Reflect config/state dirs
// remains available without per-folder trust.
package trust

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/flags"
	"github.com/GrayCodeAI/reflect/internal/fsutil"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Entry records when and why a path was trusted.
type Entry struct {
	Path      string    `json:"path"`
	TrustedAt time.Time `json:"trusted_at"`
	Reason    string    `json:"reason,omitempty"`
}

// Store is the on-disk trust database.
type Store struct {
	mu      sync.Mutex
	path    string
	Entries map[string]Entry `json:"entries"`
}

// DefaultPath returns the trust store path under Reflect state.
func DefaultPath() string {
	return filepath.Join(storage.StateDir(), "folder-trust.json")
}

// Open loads the trust store from path (or DefaultPath). Missing file is empty.
func Open(path string) (*Store, error) {
	if path == "" {
		path = DefaultPath()
	}
	s := &Store{path: path, Entries: make(map[string]Entry)}
	data, err := fsutil.ReadPinnedFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("trust store: %w", err)
	}
	if s.Entries == nil {
		s.Entries = make(map[string]Entry)
	}
	s.path = path
	return s, nil
}

// Save writes the store to disk.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}

// Trust marks path (and its canonical form) as trusted.
func (s *Store) Trust(path, reason string) error {
	abs, err := canonicalize(path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.Entries[abs] = Entry{Path: abs, TrustedAt: time.Now().UTC(), Reason: reason}
	s.mu.Unlock()
	return s.Save()
}

// Untrust removes path from the trust store.
func (s *Store) Untrust(path string) error {
	abs, err := canonicalize(path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.Entries, abs)
	s.mu.Unlock()
	return s.Save()
}

// IsTrusted reports whether path or an ancestor is in the trust store. A
// worktree is as trusted as the repository it belongs to: that one may have any
// of the same branches checked out in place.
func (s *Store) IsTrusted(path string) bool {
	abs, err := canonicalize(path)
	if err != nil {
		return false
	}
	if s.lists(abs) {
		return true
	}
	repository, ok := worktreeOf(abs)
	return ok && s.lists(repository)
}

// lists reports whether abs or an ancestor is in the trust store.
func (s *Store) lists(abs string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := abs; ; {
		if _, ok := s.Entries[p]; ok {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return false
}

// worktreeOf returns the folder of the repository that abs, or an ancestor, is
// a linked worktree of. The repository must list the worktree: anyone can put a
// .git file in a folder that names somebody's trusted repository.
func worktreeOf(abs string) (string, bool) {
	dir := abs
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
	link, err := os.ReadFile(filepath.Join(dir, ".git")) // #nosec G304 -- the worktree's own link file
	if err != nil {
		return "", false // a repository of its own
	}
	entry, ok := strings.CutPrefix(strings.TrimSpace(string(link)), "gitdir: ")
	if !ok {
		return "", false
	}
	if !filepath.IsAbs(entry) {
		entry = filepath.Join(dir, entry)
	}
	entry, err = canonicalize(entry)
	if err != nil || filepath.Base(filepath.Dir(entry)) != "worktrees" {
		return "", false
	}
	back, err := os.ReadFile(filepath.Join(entry, "gitdir")) // #nosec G304 -- Git's record of the worktree
	if err != nil {
		return "", false
	}
	listed := strings.TrimSpace(string(back))
	if !filepath.IsAbs(listed) {
		listed = filepath.Join(entry, listed)
	}
	if listed, err = canonicalize(filepath.Dir(listed)); err != nil || listed != dir {
		return "", false
	}
	common := filepath.Dir(filepath.Dir(entry))
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), true
	}
	return common, true // a bare repository
}

// List returns all trusted entries.
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, 0, len(s.Entries))
	for _, e := range s.Entries {
		out = append(out, e)
	}
	return out
}

// Enabled reports whether folder trust enforcement is active (feature flag).
func Enabled() bool {
	return flags.FolderTrust()
}

// AllowProjectAutomation is the gate for project-scoped hooks/MCP/plugins/LSP.
// When trust is disabled via flag, always allows (dev escape hatch).
// When enabled, requires the project root (or ancestor) to be trusted.
func AllowProjectAutomation(projectRoot string) error {
	if !Enabled() {
		return nil
	}
	s, err := Open("")
	if err != nil {
		return fmt.Errorf("folder trust: load store: %w", err)
	}
	if s.IsTrusted(projectRoot) {
		return nil
	}
	abs, _ := canonicalize(projectRoot)
	return fmt.Errorf("folder trust: project %q is not trusted — run `reflect trust add %s` to allow project hooks/MCP/plugins", abs, abs)
}

// projectAutomation is where a project keeps what Reflect loads or runs on its
// own once the folder is trusted.
var projectAutomation = []string{
	".reflect/hooks", ".reflect/hooks.json", ".reflect/plugins", ".reflect/extensions", ".reflect/mcp", ".reflect/skills", ".reflect/prompts",
	".agents/hooks", ".agents/plugins", ".agents/extensions", ".agents/skills", ".agents/lsp.json",
	".claude/settings.json", ".claude/settings.local.json", ".claude/hooks", ".claude/hooks.json", ".claude/skills",
	".codex/hooks.json", ".codex/skills", ".cursor/skills", ".zero/skills",
}

// Withheld lists what a project has that stays off because its folder is not
// trusted, relative to projectRoot. It is empty when nothing is lost.
func Withheld(projectRoot string) []string {
	if AllowProjectAutomation(projectRoot) == nil {
		return nil
	}
	var found []string
	for _, name := range projectAutomation {
		path := filepath.Join(projectRoot, filepath.FromSlash(name))
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if entries, err := os.ReadDir(path); info.IsDir() && err == nil && len(entries) == 0 {
			continue
		}
		found = append(found, name)
	}
	return found
}

// IsProjectPath reports whether path is under a project tree (not Reflect user state/config).
func IsProjectPath(path string) bool {
	abs, err := canonicalize(path)
	if err != nil {
		return true // fail closed: treat unknown as project
	}
	for _, root := range []string{storage.ConfigDir(), storage.StateDir(), storage.CacheDir()} {
		r, err := canonicalize(root)
		if err != nil {
			continue
		}
		if abs == r || hasPathPrefix(abs, r) {
			return false
		}
	}
	return true
}

// RequiresFolderTrust reports whether path is a project-automation location
// that must be trusted before load (hooks/plugins/MCP under the repo).
// Generic temp dirs used in tests are not gated — only well-known project
// automation roots like <repo>/.reflect/plugins.
func RequiresFolderTrust(path string) bool {
	_, required := folderToTrust(path)
	return required
}

// folderToTrust returns the folder whose trust decides whether path may load,
// and whether trust is needed at all.
func folderToTrust(path string) (string, bool) {
	abs, err := canonicalize(path)
	if err != nil {
		return path, true
	}
	if !IsProjectPath(abs) {
		return "", false
	}
	sep := string(filepath.Separator)
	markers := []string{
		sep + ".reflect" + sep + "plugins",
		sep + ".reflect" + sep + "hooks",
		sep + ".reflect" + sep + "mcp",
		sep + ".reflect" + sep + "skills",
		sep + ".reflect" + sep + "extensions",
		sep + ".reflect" + sep + "prompts",
		sep + ".agents" + sep + "extensions",
		sep + ".agents" + sep + "hooks",
		sep + ".agents" + sep + "plugins",
		sep + ".agents" + sep + "skills",
		sep + ".claude" + sep + "skills",
		sep + ".claude" + sep + "hooks",
		sep + ".codex" + sep + "skills",
		sep + ".cursor" + sep + "skills",
	}
	for _, m := range markers {
		if strings.Contains(abs, m) || strings.HasSuffix(abs, m) {
			return abs, true
		}
		// also when path ends with .reflect/plugins etc.
		if strings.HasSuffix(abs, filepath.FromSlash(strings.TrimPrefix(m, sep))) {
			return abs, true
		}
	}
	// A repository can ship .reflect/hooks as a symlink to a folder with an
	// ordinary name. Judge the path as written too: the repository that holds
	// the link must be trusted, wherever the link points. A link in the user's
	// own Reflect folders (a dotfiles checkout, say) needs no trust.
	written, err := filepath.Abs(path)
	if err != nil {
		return path, true
	}
	for _, root := range []string{storage.ConfigDir(), storage.StateDir(), storage.CacheDir()} {
		if own, err := filepath.Abs(root); err == nil && hasPathPrefix(written, own) {
			return "", false
		}
	}
	for _, m := range markers {
		if i := strings.Index(written, m); i >= 0 {
			return written[:i] + sep, true
		}
	}
	return "", false
}

// AllowLoadPath gates loading automation from path.
// User-global config/state paths always pass. Project automation roots
// (.reflect/plugins, .reflect/hooks, …) need trust when enforcement is enabled.
func AllowLoadPath(path string) error {
	if !Enabled() {
		return nil
	}
	folder, required := folderToTrust(path)
	if !required {
		return nil
	}
	return AllowProjectAutomation(folder)
}

func canonicalize(path string) (string, error) {
	if path == "" {
		path, _ = os.Getwd()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// Prefer EvalSymlinks when possible.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func hasPathPrefix(path, prefix string) bool {
	rel, err := filepath.Rel(prefix, path)
	if err != nil {
		return false
	}
	return rel != ".." && !hasDotDotPrefix(rel)
}

func hasDotDotPrefix(rel string) bool {
	return rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator)
}
