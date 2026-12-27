package hunkreview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// A change is reversible only if the file still matches the image captured
// immediately after the tool wrote it. A later shell command or editor save
// is never evidence of what the editing tool wrote.
func (t *Tracker) checkRestoreLocked(ctx context.Context, rel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.closed || !t.agentFiles[rel] || !t.direct[rel] || t.unsafe[rel] {
		return fmt.Errorf("%q: missing a reliable checkpoint", rel)
	}
	if err := safePath(t.root, rel); err != nil {
		return err
	}
	if !t.absentBefore[rel] {
		if info, err := os.Lstat(t.baselinePath(rel)); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%q: no baseline in shadow", rel)
		}
	}
	if !t.matchesAfter(rel) {
		return fmt.Errorf("%q changed after the agent edit, kept your version", rel)
	}
	return nil
}

// safePath rejects symlinks at every level, special files, and paths that
// cannot be represented unambiguously in the headers passed to git apply.
func safePath(root, rel string) error {
	if !filepath.IsLocal(rel) || rel == "." || strings.ContainsAny(rel, "\\\"") || strings.IndexFunc(rel, unicode.IsControl) >= 0 {
		return fmt.Errorf("cannot safely review path %q", rel)
	}
	path := root
	for _, part := range strings.Split(rel, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return fmt.Errorf("%q: symlink or special file refused", rel)
		}
	}
	return nil
}

func (t *Tracker) matchesAfter(rel string) bool {
	path := filepath.Join(t.root, filepath.FromSlash(rel))
	live, err := os.Lstat(path)
	if t.deleted[rel] {
		return errors.Is(err, os.ErrNotExist)
	}
	if err != nil || !live.Mode().IsRegular() {
		return false
	}
	after := t.afterPath(rel)
	saved, err := os.Lstat(after)
	if err != nil || !saved.Mode().IsRegular() || live.Size() != saved.Size() || live.Mode().Perm() != saved.Mode().Perm() {
		return false
	}
	want, err := os.ReadFile(after)
	if err != nil {
		return false
	}
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(want, got)
}
