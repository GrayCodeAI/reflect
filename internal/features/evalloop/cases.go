package evalloop

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Case describes a single-file Go repair and host-side behavioral checks.
// The model sees only Prompt and the starter file.
type Case struct {
	ID       string          `json:"id"`
	Prompt   string          `json:"prompt"`
	File     string          `json:"file"`
	Source   string          `json:"source"`
	Function string          `json:"function"`
	Inputs   json.RawMessage `json:"inputs"`
	Expected json.RawMessage `json:"expected"`
}

//go:embed cases/*.json
var builtinCases embed.FS

var (
	caseID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	goFile = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*\.go$`)
)

// LoadCases returns the built-in cases and any additional local JSON files.
func LoadCases(files []string) ([]Case, error) {
	paths, err := fs.Glob(builtinCases, "cases/*.json")
	if err != nil {
		return nil, err
	}
	var cases []Case
	seen := make(map[string]bool)
	add := func(name string, data []byte, readErr error) error {
		if readErr != nil {
			return readErr
		}
		c, err := decodeCase(data)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if seen[c.ID] {
			return fmt.Errorf("%s: duplicate task ID %q", name, c.ID)
		}
		seen[c.ID] = true
		cases = append(cases, c)
		return nil
	}
	for _, name := range paths {
		data, err := builtinCases.ReadFile(name)
		if err := add(name, data, err); err != nil {
			return nil, err
		}
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err := add(name, data, err); err != nil {
			return nil, err
		}
	}
	return cases, nil
}

func decodeCase(data []byte) (Case, error) {
	var c Case
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return c, fmt.Errorf("expected one JSON object")
	}
	return c, c.validate()
}

func (c Case) validate() error {
	if !filepath.IsLocal(c.ID) || !caseID.MatchString(c.ID) || c.ID == "all" || c.ID == "prompt" {
		return fmt.Errorf("invalid task ID %q", c.ID)
	}
	if !filepath.IsLocal(c.File) || !goFile.MatchString(c.File) || strings.HasSuffix(c.File, "_test.go") {
		return fmt.Errorf("file must be a Go source basename")
	}
	if !token.IsIdentifier(c.Function) || c.Function == "_" || strings.TrimSpace(c.Prompt) == "" || strings.TrimSpace(c.Source) == "" {
		return fmt.Errorf("task needs a function name, prompt and starter source")
	}
	if len(c.Source) > maxGradeSource || len(c.Inputs) > maxGradeJSON || len(c.Expected) > maxGradeJSON {
		return fmt.Errorf("task exceeds grader source or test vector size limit")
	}
	var in, out []json.RawMessage
	if json.Unmarshal(c.Inputs, &in) != nil || json.Unmarshal(c.Expected, &out) != nil || len(in) == 0 || len(in) != len(out) {
		return fmt.Errorf("inputs and expected must be nonempty arrays of equal length")
	}
	return nil
}

// Digest identifies the exact task and grading vectors across runs.
func (c Case) Digest() string {
	data, _ := json.Marshal(c) // A loaded case contains validated JSON.
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// SelectCases resolves IDs before any trial starts.
func SelectCases(cases []Case, ids []string) ([]Case, error) {
	if slices.Equal(ids, []string{"all"}) {
		return cases, nil
	}
	selected := make([]Case, 0, len(ids))
	seen := make(map[string]bool)
	for _, id := range ids {
		if seen[id] {
			return nil, fmt.Errorf("task %q specified twice", id)
		}
		seen[id] = true
		i := slices.IndexFunc(cases, func(c Case) bool { return c.ID == id })
		if i == -1 {
			return nil, fmt.Errorf("unknown task %q (use --list)", id)
		}
		selected = append(selected, cases[i])
	}
	return selected, nil
}
