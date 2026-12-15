package evalloop

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed spec_cases/*.json
var embeddedSpecCases embed.FS

// ClarificationOracle maps question keywords to deterministic user answers for
// ClarifyCodeBench evaluations.
type ClarificationOracle struct {
	Keyword string `json:"keyword"`
	Answer  string `json:"answer"`
}

// SpecEvalCase defines a multi-file Spec2Repo or ClarifyCodeBench benchmark case.
type SpecEvalCase struct {
	ID             string                `json:"id"`
	Suite          string                `json:"suite"` // "spec" or "clarify"
	Prompt         string                `json:"prompt"`
	SpecMarkdown   string                `json:"spec_md,omitempty"`
	TasksMarkdown  string                `json:"tasks_md,omitempty"`
	Files          map[string]string     `json:"files,omitempty"`
	TestFiles      map[string]string     `json:"test_files,omitempty"`
	VerifyCmd      string                `json:"verify_cmd"`
	Clarifications []ClarificationOracle `json:"clarifications,omitempty"`
}

// Digest returns a stable SHA-256 content digest for pin/repro tracking.
func (c SpecEvalCase) Digest() string {
	data, _ := json.Marshal(c)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (c SpecEvalCase) validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("spec eval case missing id")
	}
	if c.Suite != "spec" && c.Suite != "clarify" {
		return fmt.Errorf("spec eval case %s has invalid suite %q (want spec|clarify)", c.ID, c.Suite)
	}
	if strings.TrimSpace(c.Prompt) == "" {
		return fmt.Errorf("spec eval case %s missing prompt", c.ID)
	}
	if strings.TrimSpace(c.VerifyCmd) == "" {
		return fmt.Errorf("spec eval case %s missing verify_cmd", c.ID)
	}
	for p := range c.Files {
		if !filepath.IsLocal(p) || filepath.Clean(p) == "." {
			return fmt.Errorf("spec eval case %s has invalid file path %q", c.ID, p)
		}
	}
	for p := range c.TestFiles {
		if !filepath.IsLocal(p) || filepath.Clean(p) == "." {
			return fmt.Errorf("spec eval case %s has invalid test file path %q", c.ID, p)
		}
	}
	return nil
}

// LoadSpecCases loads multi-file Spec2Repo and ClarifyCodeBench cases from explicit
// JSON paths or (when paths is empty) the embedded spec_cases/ suite, optionally
// filtered by suite ("", "all", "spec", "clarify").
func LoadSpecCases(paths []string, suite string) ([]SpecEvalCase, error) {
	suite = strings.ToLower(strings.TrimSpace(suite))
	var rawCases []SpecEvalCase

	if len(paths) == 0 {
		entries, err := fs.ReadDir(embeddedSpecCases, "spec_cases")
		if err != nil {
			return nil, fmt.Errorf("read embedded spec cases: %w", err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
				continue
			}
			data, err := embeddedSpecCases.ReadFile("spec_cases/" + entry.Name())
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", entry.Name(), err)
			}
			var sc SpecEvalCase
			if err := json.Unmarshal(data, &sc); err != nil {
				return nil, fmt.Errorf("decode %s: %w", entry.Name(), err)
			}
			rawCases = append(rawCases, sc)
		}
	} else {
		for _, p := range paths {
			data, err := os.ReadFile(filepath.Clean(p)) // #nosec G304 -- user-supplied eval case path
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", p, err)
			}
			var sc SpecEvalCase
			if err := json.Unmarshal(data, &sc); err != nil {
				return nil, fmt.Errorf("decode %s: %w", p, err)
			}
			rawCases = append(rawCases, sc)
		}
	}

	seen := make(map[string]struct{}, len(rawCases))
	var out []SpecEvalCase
	for _, sc := range rawCases {
		if err := sc.validate(); err != nil {
			return nil, err
		}
		if _, dup := seen[sc.ID]; dup {
			return nil, fmt.Errorf("duplicate spec eval case id %q", sc.ID)
		}
		seen[sc.ID] = struct{}{}
		if suite == "" || suite == "all" || sc.Suite == suite {
			out = append(out, sc)
		}
	}
	return out, nil
}

// SelectSpecCases picks cases matching ids ("all" selects everything).
func SelectSpecCases(cases []SpecEvalCase, ids []string) ([]SpecEvalCase, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	for _, id := range ids {
		if id == "all" {
			return append([]SpecEvalCase(nil), cases...), nil
		}
	}
	byID := make(map[string]SpecEvalCase, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	var out []SpecEvalCase
	for _, id := range ids {
		c, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("unknown spec eval task %q", id)
		}
		out = append(out, c)
	}
	return out, nil
}
