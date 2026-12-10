// Package automemory implements Reflect's bounded auto-memory store
// (P1-7 / G19, concepts from Claude Code's memory index and Hermes'
// memory shapes — no code copied).
//
// Layout under the per-user state dir (storage.StateDir()):
//
//	<state>/memory/MEMORY.md          index, always loaded at session start
//	<state>/memory/topics/<slug>.md   topic bodies, loaded on demand
//
// The index is budget-capped (tokens and lines). Writes that would
// exceed the budget fail with ErrIndexOverflow and persist nothing:
// the caller must consolidate (patch summaries down or remove entries)
// via the memory tool or /memory. Nothing is ever silently evicted or
// truncated.
//
// Loader dependency: the instruction loader in internal/config is owned
// by P0-2/P1-3. This package only reads/writes the memory store under
// user state conventions (storage.StateDir) and does not depend on
// instruction-file loading.
package automemory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

const (
	// DefaultMaxIndexTokens bounds the always-loaded index.
	DefaultMaxIndexTokens = 1024
	// DefaultMaxIndexLines bounds the always-loaded index.
	DefaultMaxIndexLines = 200
	// MaxTopicBytes bounds a single topic body.
	MaxTopicBytes = 256 * 1024
	// MaxSummaryRunes bounds a one-line index summary.
	MaxSummaryRunes = 280
	// MaxSlugLen bounds a topic slug.
	MaxSlugLen = 64

	IndexFileName = "MEMORY.md"
	TopicsDirName = "topics"
)

var (
	ErrIndexOverflow = errors.New("memory index overflow")
	ErrNotFound      = errors.New("memory entry not found")
	ErrExists        = errors.New("memory entry already exists")
)

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// OverflowError reports an index budget violation. It is returned
// instead of evicting or truncating entries so the model/user is
// forced to consolidate explicitly.
type OverflowError struct {
	Tokens    int
	MaxTokens int
	Lines     int
	MaxLines  int
	IndexPath string
}

func (e *OverflowError) Error() string {
	return fmt.Sprintf("%s: MEMORY.md is %d tokens / %d lines (budget %d tokens / %d lines) at %s; "+
		"consolidate first (memory remove, or memory patch with shorter summaries, or /memory edit) — nothing was written and nothing was evicted",
		ErrIndexOverflow, e.Tokens, e.Lines, e.MaxTokens, e.MaxLines, e.IndexPath)
}

func (e *OverflowError) Unwrap() error { return ErrIndexOverflow }

// Entry is one index line: a topic file plus its one-line summary.
type Entry struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// Patch carries optional field updates for Patch. Nil fields are left
// unchanged; a non-nil empty summary/title is rejected.
type Patch struct {
	Title   *string
	Summary *string
	Content *string
}

// Store is a bounded memory store rooted at Dir.
type Store struct {
	Dir            string
	MaxIndexTokens int
	MaxIndexLines  int

	mu sync.Mutex
}

// NewStore returns a store rooted at dir ("" = default user state dir).
func NewStore(dir string) *Store {
	if dir == "" {
		dir = DefaultDir()
	}
	return &Store{
		Dir:            dir,
		MaxIndexTokens: DefaultMaxIndexTokens,
		MaxIndexLines:  DefaultMaxIndexLines,
	}
}

// DefaultDir returns <state>/memory.
func DefaultDir() string {
	return filepath.Join(storage.StateDir(), "memory")
}

// IsEnabled reports whether the model-callable memory tool is enabled.
// Default is OFF: enabled only by the memory_tool setting or the
// REFLECT_MEMORY_TOOL env override (see config.Settings.MemoryToolEnabled).
func IsEnabled() bool {
	return config.LoadSettings().MemoryToolEnabled()
}

func (s *Store) maxTokens() int {
	if s.MaxIndexTokens > 0 {
		return s.MaxIndexTokens
	}
	return DefaultMaxIndexTokens
}

func (s *Store) maxLines() int {
	if s.MaxIndexLines > 0 {
		return s.MaxIndexLines
	}
	return DefaultMaxIndexLines
}

// IndexPath returns the MEMORY.md path.
func (s *Store) IndexPath() string { return filepath.Join(s.dir(), IndexFileName) }

// TopicPath returns the topic file path for slug.
func (s *Store) TopicPath(slug string) string {
	return filepath.Join(s.dir(), TopicsDirName, slug+".md")
}

func (s *Store) dir() string {
	if s.Dir != "" {
		return s.Dir
	}
	return DefaultDir()
}

// EstimateTokens is a deterministic rough token estimate (runes/4)
// used only for budget accounting, consistent across store and tests.
func EstimateTokens(text string) int {
	n := len([]rune(text))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

// ValidateSlug checks slug is lowercase kebab-case and confined.
func ValidateSlug(slug string) error {
	if slug == "" || len(slug) > MaxSlugLen || !slugPattern.MatchString(slug) {
		return fmt.Errorf("invalid memory slug %q: use lowercase kebab-case (letters, digits, single dashes), max %d chars", slug, MaxSlugLen)
	}
	return nil
}

func cleanSummary(summary string) string {
	summary = strings.Join(strings.Fields(summary), " ")
	return summary
}

// LoadIndexRaw returns the raw index content ("" when absent).
func (s *Store) LoadIndexRaw() (string, error) {
	data, err := os.ReadFile(s.IndexPath()) // #nosec G304 -- path is under the memory store dir
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// CheckBudget returns an *OverflowError when content exceeds budget.
func (s *Store) CheckBudget(content string) error {
	tokens := EstimateTokens(content)
	lines := countLines(content)
	if tokens > s.maxTokens() || lines > s.maxLines() {
		return &OverflowError{
			Tokens: tokens, MaxTokens: s.maxTokens(),
			Lines: lines, MaxLines: s.maxLines(),
			IndexPath: s.IndexPath(),
		}
	}
	return nil
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// LoadForPrompt returns the index for session-start injection. An
// over-budget index (e.g. after a hand edit) is an explicit error,
// never a silent truncation.
func (s *Store) LoadForPrompt() (string, error) {
	raw, err := s.LoadIndexRaw()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	if err := s.CheckBudget(raw); err != nil {
		return "", err
	}
	return strings.TrimSpace(raw), nil
}

// ParseIndex parses index entries and any preserved non-entry lines.
func ParseIndex(content string) ([]Entry, []string) {
	var entries []Entry
	var other []string
	for _, line := range strings.Split(content, "\n") {
		if e, ok := parseEntryLine(line); ok {
			entries = append(entries, e)
			continue
		}
		if strings.TrimSpace(line) != "" {
			other = append(other, line)
		}
	}
	return entries, other
}

func parseEntryLine(line string) (Entry, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "- [") {
		return Entry{}, false
	}
	closeBracket := strings.Index(trimmed, "](")
	if closeBracket < 0 {
		return Entry{}, false
	}
	title := trimmed[3:closeBracket]
	rest := trimmed[closeBracket+2:]
	endParen := strings.Index(rest, ")")
	if endParen < 0 {
		return Entry{}, false
	}
	target := rest[:endParen]
	slug := strings.TrimSuffix(filepath.Base(target), ".md")
	if slug == "" || !strings.HasPrefix(target, TopicsDirName+"/") {
		return Entry{}, false
	}
	summary := strings.TrimSpace(rest[endParen+1:])
	summary = strings.TrimPrefix(summary, "—")
	summary = strings.TrimPrefix(summary, "-")
	summary = strings.TrimSpace(summary)
	return Entry{Slug: slug, Title: title, Summary: summary}, true
}

func renderIndex(entries []Entry, other []string) string {
	var b strings.Builder
	header := "# Memory Index"
	var notes []string
	headerSeen := false
	for _, line := range other {
		if !headerSeen && strings.HasPrefix(strings.TrimSpace(line), "# ") {
			header = strings.TrimSpace(line)
			headerSeen = true
			continue
		}
		notes = append(notes, line)
	}
	b.WriteString(header)
	b.WriteString("\n\n")
	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Slug < sorted[j].Slug })
	for _, e := range sorted {
		b.WriteString("- [")
		b.WriteString(e.Title)
		b.WriteString("](")
		b.WriteString(TopicsDirName + "/" + e.Slug + ".md")
		b.WriteString(") — ")
		b.WriteString(e.Summary)
		b.WriteString("\n")
	}
	for _, line := range notes {
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// List returns index entries sorted by slug.
func (s *Store) List() ([]Entry, error) {
	raw, err := s.LoadIndexRaw()
	if err != nil {
		return nil, err
	}
	entries, _ := ParseIndex(raw)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Slug < entries[j].Slug })
	return entries, nil
}

// TopicSlugs returns slugs of topic files present on disk (including
// orphans not yet in the index, e.g. hand-created files).
func (s *Store) TopicSlugs() ([]string, error) {
	dir := filepath.Join(s.dir(), TopicsDirName)
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
			continue
		}
		slugs = append(slugs, strings.TrimSuffix(de.Name(), ".md"))
	}
	sort.Strings(slugs)
	return slugs, nil
}

// UnindexedTopicSlugs returns slugs of topic files present on disk that the
// index does not reference (orphans, e.g. hand-created files), sorted. It is
// listing-only: callers render these as unindexed; nothing here adopts them
// into the index. A missing topics dir yields (nil, nil) via TopicSlugs.
func (s *Store) UnindexedTopicSlugs() ([]string, error) {
	topics, err := s.TopicSlugs()
	if err != nil {
		return nil, err
	}
	if len(topics) == 0 {
		return nil, nil
	}
	entries, err := s.List()
	if err != nil {
		return nil, err
	}
	indexed := make(map[string]bool, len(entries))
	for _, e := range entries {
		indexed[e.Slug] = true
	}
	var orphans []string
	for _, slug := range topics {
		if !indexed[slug] {
			orphans = append(orphans, slug)
		}
	}
	return orphans, nil
}

func (s *Store) findEntry(entries []Entry, slug string) (Entry, bool) {
	for _, e := range entries {
		if e.Slug == slug {
			return e, true
		}
	}
	return Entry{}, false
}

func validateSummary(summary string) (string, error) {
	cleaned := cleanSummary(summary)
	if cleaned == "" {
		return "", fmt.Errorf("memory summary is required (one line describing the topic)")
	}
	if len([]rune(cleaned)) > MaxSummaryRunes {
		return "", fmt.Errorf("memory summary exceeds %d characters (%d): shorten it explicitly — summaries are never auto-truncated", MaxSummaryRunes, len([]rune(cleaned)))
	}
	return cleaned, nil
}

func topicContent(title, body string) string {
	return "# " + title + "\n\n" + strings.TrimSpace(body) + "\n"
}

func splitTopic(content string) (title, body string) {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "# ") {
		title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[0]), "#"))
		body = strings.TrimSpace(strings.Join(lines[1:], "\n"))
		return title, body
	}
	return "", strings.TrimSpace(content)
}

// Add creates a new topic and index entry. On index overflow nothing
// is persisted (the topic write is rolled back).
func (s *Store) Add(slug, title, summary, content string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addLocked(slug, title, summary, content)
}

func (s *Store) addLocked(slug, title, summary, content string) (Entry, error) {
	if err := ValidateSlug(slug); err != nil {
		return Entry{}, err
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = slug
	}
	cleanedSummary, err := validateSummary(summary)
	if err != nil {
		return Entry{}, err
	}
	if strings.TrimSpace(content) == "" {
		return Entry{}, fmt.Errorf("memory content for %q is required", slug)
	}
	if len(content) > MaxTopicBytes {
		return Entry{}, fmt.Errorf("memory topic %q exceeds %d bytes: split it into smaller topics explicitly", slug, MaxTopicBytes)
	}
	raw, err := s.LoadIndexRaw()
	if err != nil {
		return Entry{}, err
	}
	entries, other := ParseIndex(raw)
	if _, exists := s.findEntry(entries, slug); exists {
		return Entry{}, fmt.Errorf("%w: %q (use patch to update it)", ErrExists, slug)
	}
	if _, err := os.Stat(s.TopicPath(slug)); err == nil {
		return Entry{}, fmt.Errorf("%w: topic file for %q already exists (use patch to update it)", ErrExists, slug)
	}
	entry := Entry{Slug: slug, Title: title, Summary: cleanedSummary}
	candidate := renderIndex(append(entries, entry), other)
	if err := s.CheckBudget(candidate); err != nil {
		return Entry{}, err
	}
	if err := s.ensureDirs(); err != nil {
		return Entry{}, err
	}
	if err := writeFileAtomic(s.TopicPath(slug), []byte(topicContent(title, content))); err != nil {
		return Entry{}, err
	}
	if err := writeFileAtomic(s.IndexPath(), []byte(candidate)); err != nil {
		_ = os.Remove(s.TopicPath(slug))
		return Entry{}, fmt.Errorf("write memory index: %w", err)
	}
	return entry, nil
}

// Patch updates title/summary/content for an existing entry. All
// validation (including the index budget) happens before any write.
func (s *Store) Patch(slug string, p Patch) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ValidateSlug(slug); err != nil {
		return Entry{}, err
	}
	raw, err := s.LoadIndexRaw()
	if err != nil {
		return Entry{}, err
	}
	entries, other := ParseIndex(raw)
	entry, ok := s.findEntry(entries, slug)
	if !ok {
		if _, statErr := os.Stat(s.TopicPath(slug)); statErr != nil {
			return Entry{}, fmt.Errorf("%w: %q", ErrNotFound, slug)
		}
		// Orphan topic adopted into the index on first patch.
		entry = Entry{Slug: slug, Title: slug}
	}
	if p.Title != nil {
		t := strings.Join(strings.Fields(*p.Title), " ")
		if t == "" {
			return Entry{}, fmt.Errorf("memory title must not be empty")
		}
		entry.Title = t
	}
	if p.Summary != nil {
		cleaned, err := validateSummary(*p.Summary)
		if err != nil {
			return Entry{}, err
		}
		entry.Summary = cleaned
	}
	if p.Content != nil {
		if strings.TrimSpace(*p.Content) == "" {
			return Entry{}, fmt.Errorf("memory content for %q must not be empty (use remove to delete)", slug)
		}
		if len(*p.Content) > MaxTopicBytes {
			return Entry{}, fmt.Errorf("memory topic %q exceeds %d bytes: split it into smaller topics explicitly", slug, MaxTopicBytes)
		}
	}
	updated := make([]Entry, 0, len(entries)+1)
	found := false
	for _, e := range entries {
		if e.Slug == slug {
			updated = append(updated, entry)
			found = true
		} else {
			updated = append(updated, e)
		}
	}
	if !found {
		updated = append(updated, entry)
	}
	candidate := renderIndex(updated, other)
	if err := s.CheckBudget(candidate); err != nil {
		return Entry{}, err
	}
	if err := s.ensureDirs(); err != nil {
		return Entry{}, err
	}
	if p.Content != nil {
		if err := writeFileAtomic(s.TopicPath(slug), []byte(topicContent(entry.Title, *p.Content))); err != nil {
			return Entry{}, err
		}
	} else if p.Title != nil {
		if existing, err := os.ReadFile(s.TopicPath(slug)); err == nil { // #nosec G304 -- path built from validated slug under store dir
			_, body := splitTopic(string(existing))
			if err := writeFileAtomic(s.TopicPath(slug), []byte(topicContent(entry.Title, body))); err != nil {
				return Entry{}, err
			}
		}
	}
	if err := writeFileAtomic(s.IndexPath(), []byte(candidate)); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

// Remove deletes a topic file and its index entry.
func (s *Store) Remove(slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ValidateSlug(slug); err != nil {
		return err
	}
	raw, err := s.LoadIndexRaw()
	if err != nil {
		return err
	}
	entries, other := ParseIndex(raw)
	_, inIndex := s.findEntry(entries, slug)
	_, topicErr := os.Stat(s.TopicPath(slug))
	if !inIndex && topicErr != nil {
		return fmt.Errorf("%w: %q", ErrNotFound, slug)
	}
	var kept []Entry
	for _, e := range entries {
		if e.Slug != slug {
			kept = append(kept, e)
		}
	}
	if err := writeFileAtomic(s.IndexPath(), []byte(renderIndex(kept, other))); err != nil {
		return err
	}
	if topicErr == nil {
		if err := os.Remove(s.TopicPath(slug)); err != nil {
			return fmt.Errorf("remove memory topic %q: %w", slug, err)
		}
	}
	return nil
}

// Get returns an entry and its topic body (loaded on demand).
func (s *Store) Get(slug string) (Entry, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ValidateSlug(slug); err != nil {
		return Entry{}, "", err
	}
	data, err := os.ReadFile(s.TopicPath(slug)) // #nosec G304 -- slug validated, path confined to store topics dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, "", fmt.Errorf("%w: %q", ErrNotFound, slug)
		}
		return Entry{}, "", err
	}
	title, body := splitTopic(string(data))
	raw, _ := s.LoadIndexRaw()
	entries, _ := ParseIndex(raw)
	entry, ok := s.findEntry(entries, slug)
	if !ok {
		entry = Entry{Slug: slug, Title: title}
	}
	if entry.Title == "" {
		entry.Title = title
	}
	return entry, body, nil
}

func (s *Store) ensureDirs() error {
	if err := os.MkdirAll(filepath.Join(s.dir(), TopicsDirName), 0o750); err != nil {
		return fmt.Errorf("create memory dir: %w", err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create dir for %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
