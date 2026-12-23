package permissions

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/home"
)

// FileNames returns the names by which a rule may know a file: its absolute
// path and, below the workspace root, also its path from there. An empty root
// is the directory of the process. real has the names of the file that is used
// in the end, written those of the path as it was given; they differ when a
// link leads elsewhere.
func FileNames(root, file string) (real, written []string) {
	if root == "" {
		root, _ = os.Getwd()
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(root, file)
	}
	file = filepath.Clean(file)
	target := resolveLinks(file)
	if rel, err := filepath.Rel(resolveLinks(root), target); err == nil && filepath.IsLocal(rel) {
		real = namesBelow(root, filepath.Join(root, rel))
	}
	if !slices.Contains(real, target) {
		real = append(real, target)
	}
	return real, namesBelow(root, file)
}

func namesBelow(root, file string) []string {
	if rel, err := filepath.Rel(root, file); err == nil && filepath.IsLocal(rel) {
		return []string{file, rel}
	}
	return []string{file}
}

// resolveLinks follows the links in a path, also those that lead to a file
// which does not exist yet.
func resolveLinks(file string) string {
	dir, rest := file, ""
	for range 255 {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if target, err := os.Readlink(dir); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(resolveLinks(parent), target)
			}
			dir = target
			continue
		}
		dir, rest = parent, filepath.Join(filepath.Base(dir), rest)
	}
	return file
}

// nameMatches reports whether a rule pattern covers one name of an action.
func nameMatches(pattern, name string, allow bool) bool {
	if expanded, err := home.Expand(pattern); err == nil {
		pattern = expanded
	}
	if grantMatchPattern(pattern, name) {
		return true
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	if !filepath.IsAbs(pattern) {
		// Without a directory an allow rule is for files of the workspace.
		return (!allow || !filepath.IsAbs(name)) && pathMatches(pattern, name)
	}
	if pathMatches(pattern, name) {
		return true
	}
	// The directory of the rule can be a link itself, like /tmp on macOS.
	pattern = filepath.Clean(pattern)
	fixed, _, _ := strings.Cut(pattern, "*")
	dir := filepath.Dir(fixed + "x")
	pattern = filepath.Join(resolveLinks(dir), pattern[len(dir):])
	return grantMatchPattern(pattern, name) || pathMatches(pattern, name)
}

// pathMatches holds a path against a pattern in the way of the instruction
// files: a pattern without a slash is for the last element of the path, and **
// stands for any number of directories.
func pathMatches(pattern, name string) bool {
	pattern, name = filepath.ToSlash(pattern), filepath.ToSlash(name)
	if !strings.Contains(pattern, "/") {
		matched, _ := path.Match(pattern, path.Base(name))
		return matched
	}
	return segmentsMatch(strings.Split(strings.TrimPrefix(pattern, "./"), "/"), strings.Split(name, "/"))
}

func segmentsMatch(pattern, name []string) bool {
	switch {
	case len(pattern) == 0:
		return len(name) == 0
	case pattern[0] == "**":
		return segmentsMatch(pattern[1:], name) || len(name) > 0 && segmentsMatch(pattern, name[1:])
	case len(name) == 0:
		return false
	}
	matched, _ := path.Match(pattern[0], name[0])
	return matched && segmentsMatch(pattern[1:], name[1:])
}
