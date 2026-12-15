// Package multiworkspace coordinates multi-repository workspaces defined by
// `.reflect/workspace.json`, providing atomic transactional git worktree
// creation, cross-repo status inspection, and automatic rollback on failure.
package multiworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

const (
	ManifestVersion = 1
	ManifestRelPath = ".reflect/workspace.json"
)

// RepoSpec declares one member repository in a coordinated multi-repo workspace.
type RepoSpec struct {
	Alias      string `json:"alias"`
	Path       string `json:"path"`
	BaseBranch string `json:"base_branch,omitempty"`
	Role       string `json:"role,omitempty"`
}

// Manifest is the `.reflect/workspace.json` workspace definition.
type Manifest struct {
	Version int        `json:"version"`
	Name    string     `json:"name"`
	Repos   []RepoSpec `json:"repos"`
}

// MemberWorktree records one repository's isolated worktree inside a Transaction.
type MemberWorktree struct {
	Alias        string `json:"alias"`
	RepoRoot     string `json:"repo_root"`
	WorktreePath string `json:"worktree_path"`
	Branch       string `json:"branch"`
	cleanup      func()
}

// Transaction represents an atomically created set of coordinated git worktrees
// spanning every repository in a Manifest on a shared branch name.
type Transaction struct {
	ID        string           `json:"id"`
	Branch    string           `json:"branch"`
	CreatedAt time.Time        `json:"created_at"`
	Members   []MemberWorktree `json:"members"`
}

// MemberStatus summarizes git state for one member repository or worktree.
type MemberStatus struct {
	Alias      string `json:"alias"`
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	DirtyFiles int    `json:"dirty_files"`
	Clean      bool   `json:"clean"`
	Err        string `json:"error,omitempty"`
}

// LoadManifest reads and validates `.reflect/workspace.json` under rootDir.
func LoadManifest(rootDir string) (Manifest, error) {
	path := filepath.Join(rootDir, ManifestRelPath)
	data, err := os.ReadFile(path) // #nosec G304 -- workspace manifest under rootDir
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse %s: %w", ManifestRelPath, err)
	}
	if err := m.Validate(rootDir); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// SaveManifest atomically writes `.reflect/workspace.json` under rootDir.
func SaveManifest(rootDir string, m Manifest) error {
	if m.Version == 0 {
		m.Version = ManifestVersion
	}
	if err := m.Validate(rootDir); err != nil {
		return err
	}
	path := filepath.Join(rootDir, ManifestRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create .reflect dir: %w", err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encode workspace manifest: %w", err)
	}
	return installtxn.WriteFileAtomically(path, append(data, '\n'), 0o600)
}

// DiscoverRepos scans immediate child directories of rootDir for git repositories
// and builds a ready-to-save Manifest.
func DiscoverRepos(rootDir, name string) (Manifest, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return Manifest{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(rootDir)
	}
	var repos []RepoSpec
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		candidate := filepath.Join(rootDir, ent.Name())
		if _, err := os.Stat(filepath.Join(candidate, ".git")); err == nil {
			repos = append(repos, RepoSpec{
				Alias: ent.Name(),
				Path:  ent.Name(),
			})
		}
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Alias < repos[j].Alias })
	if len(repos) == 0 {
		return Manifest{}, fmt.Errorf("no git repositories found under %s", rootDir)
	}
	return Manifest{Version: ManifestVersion, Name: name, Repos: repos}, nil
}

// Validate enforces clean aliases, non-empty paths, and existing member repos.
func (m Manifest) Validate(rootDir string) error {
	if m.Version != ManifestVersion {
		return fmt.Errorf("unsupported workspace manifest version %d (want %d)", m.Version, ManifestVersion)
	}
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("workspace manifest requires a non-empty name")
	}
	if len(m.Repos) == 0 {
		return errors.New("workspace manifest requires at least one repository")
	}
	seen := make(map[string]bool, len(m.Repos))
	for _, r := range m.Repos {
		alias := strings.TrimSpace(r.Alias)
		if alias == "" {
			return errors.New("workspace repo entry missing alias")
		}
		if seen[alias] {
			return fmt.Errorf("duplicate workspace repo alias %q", alias)
		}
		seen[alias] = true
		if strings.TrimSpace(r.Path) == "" {
			return fmt.Errorf("workspace repo %q missing path", alias)
		}
		resolved := resolveRepoPath(rootDir, r.Path)
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("workspace repo %q path %s is not a directory", alias, resolved)
		}
	}
	return nil
}

// Coordinator executes atomic multi-repo worktree transactions and status checks.
type Coordinator struct {
	RootDir  string
	Manifest Manifest
}

// NewCoordinator constructs a Coordinator for a validated multi-repo workspace.
func NewCoordinator(rootDir string, manifest Manifest) (*Coordinator, error) {
	if err := manifest.Validate(rootDir); err != nil {
		return nil, err
	}
	return &Coordinator{RootDir: rootDir, Manifest: manifest}, nil
}

// CreateTransaction atomically creates coordinated git worktrees on branchName
// across every repository in the manifest and runs any `.reflect/worktree.setup.sh`
// hooks. If any repository fails, all previously created worktrees are rolled
// back immediately so no partial cross-repo branch state leaks.
func (c *Coordinator) CreateTransaction(ctx context.Context, branchName string) (*Transaction, error) {
	branchName = strings.TrimSpace(branchName)
	if branchName == "" {
		return nil, errors.New("multiworkspace: branch name is required")
	}
	txn := &Transaction{
		ID:        fmt.Sprintf("mwt-%d", time.Now().UnixNano()),
		Branch:    branchName,
		CreatedAt: time.Now().UTC(),
		Members:   make([]MemberWorktree, 0, len(c.Manifest.Repos)),
	}
	for _, repo := range c.Manifest.Repos {
		repoRoot := resolveRepoPath(c.RootDir, repo.Path)
		wtPath, actualBranch, cleanup, err := gitworktree.CreateWithBranch(ctx, repoRoot, branchName)
		if err != nil {
			txn.Rollback()
			return nil, fmt.Errorf("multiworkspace: create worktree for %q (%s): %w (rolled back %d prior repo(s))",
				repo.Alias, repoRoot, err, len(txn.Members))
		}
		_, _ = workspace.RunWorktreeSetupHook(ctx, repoRoot, wtPath, workspace.SetupOptions{})
		txn.Members = append(txn.Members, MemberWorktree{
			Alias:        repo.Alias,
			RepoRoot:     repoRoot,
			WorktreePath: wtPath,
			Branch:       actualBranch,
			cleanup:      cleanup,
		})
	}
	return txn, nil
}

// Rollback cleans up every worktree created in this transaction.
func (t *Transaction) Rollback() {
	if t == nil {
		return
	}
	for i := len(t.Members) - 1; i >= 0; i-- {
		if t.Members[i].cleanup != nil {
			t.Members[i].cleanup()
			t.Members[i].cleanup = nil
		}
	}
}

// Status reports git branch and working-tree cleanliness across all manifest repos.
func (c *Coordinator) Status(ctx context.Context) []MemberStatus {
	out := make([]MemberStatus, 0, len(c.Manifest.Repos))
	for _, repo := range c.Manifest.Repos {
		repoRoot := resolveRepoPath(c.RootDir, repo.Path)
		out = append(out, inspectGitDir(ctx, repo.Alias, repoRoot))
	}
	return out
}

// TransactionStatus reports git branch and cleanliness across every active
// worktree in txn.
func TransactionStatus(ctx context.Context, txn *Transaction) []MemberStatus {
	if txn == nil {
		return nil
	}
	out := make([]MemberStatus, 0, len(txn.Members))
	for _, m := range txn.Members {
		out = append(out, inspectGitDir(ctx, m.Alias, m.WorktreePath))
	}
	return out
}

func inspectGitDir(ctx context.Context, alias, dir string) MemberStatus {
	st := MemberStatus{Alias: alias, Path: dir}
	branchCmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD") // #nosec G204 -- fixed git binary and args
	bOut, err := branchCmd.CombinedOutput()
	if err != nil {
		st.Err = strings.TrimSpace(string(bOut))
		if st.Err == "" {
			st.Err = err.Error()
		}
		return st
	}
	st.Branch = strings.TrimSpace(string(bOut))

	statusCmd := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain") // #nosec G204 -- fixed git binary and args
	sOut, err := statusCmd.CombinedOutput()
	if err != nil {
		st.Err = err.Error()
		return st
	}
	lines := strings.Split(strings.TrimSpace(string(sOut)), "\n")
	dirty := 0
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			dirty++
		}
	}
	st.DirtyFiles = dirty
	st.Clean = dirty == 0
	return st
}

func resolveRepoPath(rootDir, rel string) string {
	if filepath.IsAbs(rel) {
		return filepath.Clean(rel)
	}
	return filepath.Clean(filepath.Join(rootDir, rel))
}
