package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const linkedWorktreeMaxPointerBytes = 8192

var gitdirPointerRe = regexp.MustCompile(`(?m)^gitdir:[ \t]*(.+?)[ \t\r]*$`)

// LinkedWorktree holds the validated shared common `.git` directory and worktree
// admin directory for a checkout created with `git worktree add`.
type LinkedWorktree struct {
	Common         string
	Administration string
}

// ResolveLinkedWorktree inspects root using DSH sandbox-policy-git bidirectional
// validation:
// 1. `<root>/.git` is a regular file with `gitdir: <admin>`
// 2. `<admin>` sits under `<common>/worktrees/<name>`
// 3. `<admin>/commondir` resolves to `<common>` and `<admin>/gitdir` resolves to `<root>/.git`
// 4. `<common>` is disjoint from `<root>` and contains `HEAD`, `objects`, `refs`.
func ResolveLinkedWorktree(root string) (LinkedWorktree, bool) {
	if strings.TrimSpace(root) == "" {
		return LinkedWorktree{}, false
	}
	checkout, err := realDir(root)
	if err != nil {
		return LinkedWorktree{}, false
	}
	gitFile := filepath.Join(checkout, ".git")
	info, err := os.Lstat(gitFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() > linkedWorktreeMaxPointerBytes {
		return LinkedWorktree{}, false
	}
	rawPointer, err := os.ReadFile(gitFile)
	if err != nil {
		return LinkedWorktree{}, false
	}
	m := gitdirPointerRe.FindSubmatch(rawPointer)
	if len(m) != 2 {
		return LinkedWorktree{}, false
	}
	adminPath := resolveRel(checkout, strings.TrimSpace(string(m[1])))
	admin, err := realDir(adminPath)
	if err != nil || filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return LinkedWorktree{}, false
	}
	common := filepath.Dir(filepath.Dir(admin))

	commonPtr, ok := readSmallPointerFile(filepath.Join(admin, "commondir"))
	if !ok {
		return LinkedWorktree{}, false
	}
	resolvedCommon, err := realDir(resolveRel(admin, commonPtr))
	if err != nil || resolvedCommon != common {
		return LinkedWorktree{}, false
	}

	backPtr, ok := readSmallPointerFile(filepath.Join(admin, "gitdir"))
	if !ok {
		return LinkedWorktree{}, false
	}
	backResolved := resolveRel(admin, backPtr)
	if rdir, err := filepath.EvalSymlinks(filepath.Dir(backResolved)); err == nil {
		backResolved = filepath.Join(rdir, filepath.Base(backResolved))
	}
	if backResolved != filepath.Join(checkout, ".git") {
		return LinkedWorktree{}, false
	}

	if pathWithin(common, checkout) || pathWithin(checkout, common) {
		return LinkedWorktree{}, false
	}
	if !isGitCommonDir(common) {
		return LinkedWorktree{}, false
	}
	return LinkedWorktree{Common: common, Administration: admin}, true
}

func resolveRel(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(base, p))
}

func realDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.IsDir() {
		return "", os.ErrNotExist
	}
	return resolved, nil
}

func readSmallPointerFile(path string) (string, bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > linkedWorktreeMaxPointerBytes {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	trimmed := strings.TrimSpace(string(raw))
	return trimmed, trimmed != ""
}

func isGitCommonDir(common string) bool {
	if st, err := os.Lstat(filepath.Join(common, "HEAD")); err != nil || !st.Mode().IsRegular() {
		return false
	}
	if st, err := os.Lstat(filepath.Join(common, "objects")); err != nil || !st.IsDir() {
		return false
	}
	if st, err := os.Lstat(filepath.Join(common, "refs")); err != nil || !st.IsDir() {
		return false
	}
	return true
}

func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}
