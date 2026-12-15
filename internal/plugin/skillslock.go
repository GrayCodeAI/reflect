package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Skills lockfile, modeled on Autohand Code CLI's skills-lock.json:
// a per-scope record of every installed community skill with its source
// and content hash, so installs are auditable and drift is detectable.

const skillsLockVersion = 1

// SkillsLockEntry pins one installed skill.
type SkillsLockEntry struct {
	Source       string `json:"source"`                  // e.g. "owner/repo"
	SourceType   string `json:"source_type"`             // "github" or "bundle"
	SkillPath    string `json:"skill_path,omitempty"`    // path inside the repo
	Version      string `json:"version,omitempty"`       // pinned semver version
	Ref          string `json:"ref,omitempty"`           // immutable tag ref (e.g. skill/<name>/v<version>)
	Commit       string `json:"commit,omitempty"`        // HEAD sha at install time
	BundleSHA256 string `json:"bundle_sha256,omitempty"` // sha256 of verified .tar.gz bundle
	TreeSHA256   string `json:"tree_sha256,omitempty"`   // canonical tree digest of installed bundle
	ComputedHash string `json:"computed_hash"`           // sha256 of the installed SKILL.md
}

// SkillsLock is the lockfile document.
type SkillsLock struct {
	Version int                        `json:"version"`
	Skills  map[string]SkillsLockEntry `json:"skills"`
}

// SkillsLockPath returns the lockfile location for an install scope.
func SkillsLockPath(scope string) string {
	var base string
	if scope == "project" {
		base = filepath.Join(storage.ProjectStateDir("."), "skills")
	} else {
		base = filepath.Join(storage.StateDir(), "skills")
	}
	return filepath.Join(base, "skills-lock.json")
}

// LoadSkillsLock reads the lockfile for a scope; a missing file yields an
// empty lock, not an error.
func LoadSkillsLock(scope string) (*SkillsLock, error) {
	data, err := os.ReadFile(SkillsLockPath(scope)) // #nosec G304 -- path is derived from the fixed per-scope skills dir, not raw external input
	if err != nil {
		if os.IsNotExist(err) {
			return &SkillsLock{Version: skillsLockVersion, Skills: map[string]SkillsLockEntry{}}, nil
		}
		return nil, fmt.Errorf("read skills lock: %w", err)
	}
	var lock SkillsLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse skills lock: %w", err)
	}
	if lock.Skills == nil {
		lock.Skills = map[string]SkillsLockEntry{}
	}
	lock.Version = skillsLockVersion
	return &lock, nil
}

// Save writes the lockfile atomically.
func (l *SkillsLock) Save(scope string) error {
	l.Version = skillsLockVersion
	path := SkillsLockPath(scope)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create skills dir: %w", err)
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("encode skills lock: %w", err)
	}
	return installtxn.WriteFileAtomically(path, append(data, '\n'), 0o600)
}

// Verify recomputes the installed SKILL.md hash for every locked skill and
// reports drift as human-readable lines: a missing SKILL.md, a hash mismatch
// (content changed since install), or an entry with no recorded hash (older
// lockfiles predate hash recording). It never modifies anything; callers
// decide whether to warn or fail.
func (l *SkillsLock) Verify(skillDir string) []string {
	if l == nil {
		return nil
	}
	names := make([]string, 0, len(l.Skills))
	for name := range l.Skills {
		names = append(names, name)
	}
	sort.Strings(names)
	var drift []string
	for _, name := range names {
		entry := l.Skills[name]
		path := filepath.Join(skillDir, sanitizeName(name), "SKILL.md")
		data, err := os.ReadFile(path) // #nosec G304 -- path is the fixed per-skill file under the skills dir, not raw external input
		if err != nil {
			if os.IsNotExist(err) {
				drift = append(drift, fmt.Sprintf("skill %q is in the lockfile but SKILL.md is missing", name))
			} else {
				drift = append(drift, fmt.Sprintf("skill %q SKILL.md is unreadable: %v", name, err))
			}
			continue
		}
		if entry.ComputedHash == "" {
			drift = append(drift, fmt.Sprintf("skill %q has no recorded hash; reinstall to pin it", name))
			continue
		}
		if got := HashSkillContent(data); got != entry.ComputedHash {
			drift = append(drift, fmt.Sprintf("skill %q SKILL.md changed since install (lock drift)", name))
			continue
		}
		if entry.TreeSHA256 != "" {
			gotTree, treeErr := computeSkillTreeSHA256(filepath.Join(skillDir, sanitizeName(name)))
			if treeErr != nil {
				drift = append(drift, fmt.Sprintf("skill %q tree could not be verified: %v", name, treeErr))
			} else if !strings.EqualFold(gotTree, entry.TreeSHA256) {
				drift = append(drift, fmt.Sprintf("skill %q directory contents changed since install (tree drift)", name))
			}
		}
	}
	return drift
}

func computeSkillTreeSHA256(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	files := make(map[string]string)
	walkErr := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular file %q in skill tree", rel)
		}
		data, readErr := root.ReadFile(rel)
		if readErr != nil {
			return readErr
		}
		files[filepath.ToSlash(rel)] = HashSkillContent(data)
		return nil
	})
	if walkErr != nil {
		return "", walkErr
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	h := sha256.New()
	for _, rel := range names {
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", rel, files[rel])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyInstalledSkills loads the scope lockfile and reports installed-skill
// drift. A missing or unreadable lockfile yields no warnings (nothing pinned
// means nothing to verify); the returned lines are for display only.
func VerifyInstalledSkills(scope string) []string {
	lock, err := LoadSkillsLock(scope)
	if err != nil {
		return nil
	}
	return lock.Verify(filepath.Dir(SkillsLockPath(scope)))
}

// Set records or updates the entry for one skill.
func (l *SkillsLock) Set(name string, entry SkillsLockEntry) {
	if l.Skills == nil {
		l.Skills = map[string]SkillsLockEntry{}
	}
	l.Skills[name] = entry
}

// Delete removes a skill from the lock; returns false when absent.
func (l *SkillsLock) Delete(name string) bool {
	if _, ok := l.Skills[name]; !ok {
		return false
	}
	delete(l.Skills, name)
	return true
}

// HashSkillContent hashes the final SKILL.md bytes written to disk.
func HashSkillContent(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
