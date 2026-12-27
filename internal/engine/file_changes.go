package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// FileChange is what one tool call did to a file, for hosts that show it.
type FileChange struct {
	// Path is absolute.
	Path string
	// Old and New are the lines that changed with a few lines around them,
	// secrets redacted.
	Old, New string
	// Line is the first line of New in the file, counted from 1.
	Line int
	// Created and Deleted mean there was no file before, or is none now.
	Created, Deleted bool
}

const (
	// maxShownFile bounds the files whose changes are shown.
	maxShownFile = 1 << 20
	// changeContext is how many unchanged lines surround a change.
	changeContext = 3
)

// fileChanges collects what one tool call does to files.
type fileChanges struct {
	dir    string
	mu     sync.Mutex
	before []shownFile
}

type shownFile struct {
	path   string
	text   string
	exists bool
	// opaque means the file is too large or isn't text.
	opaque bool
}

func readShown(path string) shownFile {
	file := shownFile{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		file.opaque = !os.IsNotExist(err)
		return file
	}
	file.exists = true
	if !info.Mode().IsRegular() || info.Size() > maxShownFile {
		file.opaque = true
		return file
	}
	data, err := os.ReadFile(path) // #nosec G304 -- a file the user's tool call is changing
	if err != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		file.opaque = true
		return file
	}
	file.text = string(data)
	return file
}

// begin records path before the tool changes it.
func (c *fileChanges) begin(path string) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.dir, path)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.ContainsFunc(c.before, func(f shownFile) bool { return f.path == path }) {
		c.before = append(c.before, readShown(path))
	}
}

// done returns what changed since begin, passing file contents through redact.
func (c *fileChanges) done(redact func(string) string) []FileChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	var changes []FileChange
	for _, before := range c.before {
		after := readShown(before.path)
		if before.opaque || after.opaque || (before.exists == after.exists && before.text == after.text) {
			continue
		}
		changes = append(changes, fileChange(before, after, redact))
	}
	return changes
}

func fileChange(before, after shownFile, redact func(string) string) FileChange {
	change := FileChange{Path: before.path, Created: !before.exists, Deleted: !after.exists}
	change.Old, change.New, change.Line = changedPart(before.text, after.text)
	if redact != nil {
		change.Old, change.New = redact(change.Old), redact(change.New)
	}
	return change
}

// PreviewWrite returns what writing text to the file at path would change,
// for hosts that ask first. It returns false when there is nothing to show.
func (s *ToolService) PreviewWrite(path, text string) (FileChange, bool) {
	// Permission is still pending here. Never preview files outside the
	// session workspace, including through a symlinked directory.
	root, err := filepath.Abs(s.WorkingDir())
	if err != nil {
		return FileChange{}, false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return FileChange{}, false
	}
	cur := root
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, component)
		info, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			break
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return FileChange{}, false
		}
	}
	before, after := readShown(path), shownFile{path: path, exists: true, text: text}
	if before.opaque || len(text) > maxShownFile || (before.exists && before.text == text) {
		return FileChange{}, false
	}
	return fileChange(before, after, s.deps.redactOutput), true
}

// changedPart cuts two versions of a file down to the lines between the first
// and the last difference, with changeContext lines around them. line is where
// that part starts, counted from 1.
func changedPart(before, after string) (old, now string, line int) {
	a, b := strings.SplitAfter(before, "\n"), strings.SplitAfter(after, "\n")
	shared := min(len(a), len(b))
	head := 0
	for head < shared && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < shared-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	head, tail = max(0, head-changeContext), max(0, tail-changeContext)
	return strings.Join(a[head:len(a)-tail], ""), strings.Join(b[head:len(b)-tail], ""), head + 1
}
