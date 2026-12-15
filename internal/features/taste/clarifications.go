package taste

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	clarificationStoreVersion = 1
	maxClarificationEntries   = 100
)

// ClarificationEntry captures a user decision from AskUserQuestion or
// SpecInterview so repeated runs across sessions reuse settled choices (CAPA).
type ClarificationEntry struct {
	Question  string    `json:"question"`
	Answer    string    `json:"answer"`
	Decision  string    `json:"decision,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	Keywords  []string  `json:"keywords,omitempty"`
	ProjectID string    `json:"project_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type clarificationEnvelope struct {
	Version int                  `json:"version"`
	Entries []ClarificationEntry `json:"entries"`
}

var clarificationStopwords = map[string]struct{}{
	"about": {}, "after": {}, "again": {}, "also": {}, "before": {}, "between": {},
	"build": {}, "change": {}, "could": {}, "create": {}, "does": {}, "each": {},
	"from": {}, "have": {}, "into": {}, "make": {}, "more": {}, "need": {}, "none": {},
	"only": {}, "other": {}, "prefer": {}, "preference": {}, "project": {}, "should": {},
	"some": {}, "spec": {}, "that": {}, "their": {}, "them": {}, "then": {}, "there": {},
	"these": {}, "this": {}, "those": {}, "using": {}, "want": {}, "what": {}, "when": {},
	"where": {}, "which": {}, "while": {}, "will": {}, "with": {}, "would": {}, "your": {},
}

// RecordClarification stores or updates a resolved clarification entry under
// <baseDir>/clarifications/<projectID>.json so Store.List() stays clean.
func (s *Store) RecordClarification(projectID string, entry ClarificationEntry) error {
	if strings.TrimSpace(entry.Question) == "" || strings.TrimSpace(entry.Answer) == "" {
		return nil
	}
	if strings.TrimSpace(projectID) == "" {
		projectID = "global"
	}
	entry.Question = strings.TrimSpace(entry.Question)
	entry.Answer = strings.TrimSpace(entry.Answer)
	entry.Decision = strings.TrimSpace(entry.Decision)
	entry.Topic = strings.TrimSpace(entry.Topic)
	entry.ProjectID = projectID
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = time.Now().UTC()
	}
	if len(entry.Keywords) == 0 {
		entry.Keywords = ExtractClarificationKeywords(entry.Question + " " + entry.Topic + " " + entry.Decision)
	}

	path := s.clarificationPath(projectID)
	existing, err := s.readClarificationFile(path)
	if err != nil {
		return err
	}

	key := normalizeClarificationKey(entry.Question)
	updated := make([]ClarificationEntry, 0, len(existing)+1)
	updated = append(updated, entry)
	for _, item := range existing {
		if normalizeClarificationKey(item.Question) == key {
			continue
		}
		updated = append(updated, item)
	}
	if len(updated) > maxClarificationEntries {
		updated = updated[:maxClarificationEntries]
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create clarification dir: %w", err)
	}
	data, err := json.MarshalIndent(clarificationEnvelope{
		Version: clarificationStoreVersion,
		Entries: updated,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal clarifications: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write clarifications: %w", err)
	}
	return nil
}

// LoadClarifications loads resolved clarifications for projectID plus global
// fallbacks, with project-specific entries taking precedence.
func (s *Store) LoadClarifications(projectID string) ([]ClarificationEntry, error) {
	if strings.TrimSpace(projectID) == "" {
		projectID = "global"
	}
	projEntries, err := s.readClarificationFile(s.clarificationPath(projectID))
	if err != nil {
		return nil, err
	}
	if projectID == "global" {
		return projEntries, nil
	}
	globalEntries, err := s.readClarificationFile(s.clarificationPath("global"))
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(projEntries))
	merged := make([]ClarificationEntry, 0, len(projEntries)+len(globalEntries))
	for _, e := range projEntries {
		seen[normalizeClarificationKey(e.Question)] = struct{}{}
		merged = append(merged, e)
	}
	for _, e := range globalEntries {
		key := normalizeClarificationKey(e.Question)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, e)
	}
	return merged, nil
}

// MatchClarifications returns entries whose keywords or topic overlap prompt.
func MatchClarifications(entries []ClarificationEntry, prompt string) []ClarificationEntry {
	promptTokens := tokenSet(prompt)
	if len(promptTokens) == 0 || len(entries) == 0 {
		return nil
	}
	type scored struct {
		entry ClarificationEntry
		hits  int
	}
	var matches []scored
	for _, e := range entries {
		hits := 0
		for _, kw := range e.Keywords {
			if _, ok := promptTokens[strings.ToLower(kw)]; ok {
				hits++
			}
		}
		if e.Topic != "" {
			for tok := range tokenSet(e.Topic) {
				if _, ok := promptTokens[tok]; ok {
					hits++
				}
			}
		}
		if hits > 0 {
			matches = append(matches, scored{entry: e, hits: hits})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].hits != matches[j].hits {
			return matches[i].hits > matches[j].hits
		}
		return matches[i].entry.UpdatedAt.After(matches[j].entry.UpdatedAt)
	})
	out := make([]ClarificationEntry, len(matches))
	for i, m := range matches {
		out[i] = m.entry
	}
	return out
}

// FormatClarificationMemory renders settled CAPA preferences for prompt injection.
func FormatClarificationMemory(entries []ClarificationEntry, limit int) string {
	if len(entries) == 0 {
		return ""
	}
	if limit <= 0 || limit > len(entries) {
		limit = len(entries)
	}
	var b strings.Builder
	b.WriteString("<capa_clarification_memory>\n")
	b.WriteString("Reuse these settled user preferences unless the current request explicitly overrides them:\n")
	for _, e := range entries[:limit] {
		val := e.Answer
		if e.Decision != "" && e.Decision != e.Topic && !strings.EqualFold(e.Decision, e.Answer) {
			val = fmt.Sprintf("%s (%s)", e.Answer, e.Decision)
		}
		fmt.Fprintf(&b, "- %s -> %s\n", e.Question, val)
	}
	b.WriteString("</capa_clarification_memory>")
	return b.String()
}

// ExtractClarificationKeywords extracts deduplicated lowercased index tokens.
func ExtractClarificationKeywords(text string) []string {
	set := tokenSet(text)
	out := make([]string, 0, len(set))
	for tok := range set {
		out = append(out, tok)
	}
	sort.Strings(out)
	return out
}

func (s *Store) clarificationPath(projectID string) string {
	return filepath.Join(s.baseDir, "clarifications", sanitizeProjectID(projectID)+".json")
}

func (s *Store) readClarificationFile(path string) ([]ClarificationEntry, error) {
	data, err := os.ReadFile(filepath.Clean(path)) // #nosec G304 -- path constrained by sanitizeProjectID inside store dir
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read clarifications: %w", err)
	}
	var env clarificationEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("unmarshal clarifications: %w", err)
	}
	return env.Entries, nil
}

func normalizeClarificationKey(q string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(q))), " ")
}

func tokenSet(text string) map[string]struct{} {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	set := make(map[string]struct{}, len(words))
	for _, w := range words {
		if len(w) < 4 {
			continue
		}
		if _, stop := clarificationStopwords[w]; stop {
			continue
		}
		set[w] = struct{}{}
	}
	return set
}
