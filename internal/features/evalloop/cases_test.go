package evalloop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogSeparatesStarterAndSolution(t *testing.T) {
	cases, err := LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	solutions := map[string]string{
		"normalize-label": `package main

import "strings"

func NormalizeLabel(s string) string {
	return strings.TrimSpace(strings.ToLower(s))
}
`,
		"stable-unique": `package main

func StableUnique(items []string) []string {
	seen := make(map[string]bool)
	out := []string{}
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}
`,
		"page-window": `package main

type Page struct {
	Items []string
	Offset, Limit int
}

func PageWindow(p Page) []string {
	start := min(max(0, p.Offset), len(p.Items))
	count := min(max(0, p.Limit), len(p.Items)-start)
	return append([]string{}, p.Items[start:start+count]...)
}
`,
		"clamp-int": `package main

type Range struct {
	Value int
	Min   int
	Max   int
}

func ClampInt(r Range) int {
	if r.Min > r.Max {
		return r.Min
	}
	if r.Value < r.Min {
		return r.Min
	}
	if r.Value > r.Max {
		return r.Max
	}
	return r.Value
}
`,
		"parse-cents": `package main

import "strings"

func ParseCents(input string) int {
	s := strings.TrimSpace(input)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0
	}
	digits := func(v string) bool {
		for _, ch := range v {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		return true
	}
	if !digits(parts[0]) {
		return 0
	}
	dollars := 0
	for _, ch := range parts[0] {
		dollars = dollars*10 + int(ch-'0')
	}
	frac := ""
	if len(parts) == 2 {
		if !digits(parts[1]) {
			return 0
		}
		frac = parts[1]
	}
	if len(frac) > 2 {
		frac = frac[:2]
	}
	frac += "00"
	cents := int(frac[0]-'0')*10 + int(frac[1]-'0')
	return dollars*100 + cents
}
`,
		"window-sums": `package main

type WindowRequest struct {
	Values []int
	Size   int
}

func WindowSums(r WindowRequest) []int {
	if r.Size <= 0 || r.Size > len(r.Values) {
		return []int{}
	}
	out := []int{}
	for i := 0; i <= len(r.Values)-r.Size; i++ {
		sum := 0
		for _, v := range r.Values[i : i+r.Size] {
			sum += v
		}
		out = append(out, sum)
	}
	return out
}
`,
		"count-words": `package main

import "strings"

func CountWords(text string) map[string]int {
	counts := make(map[string]int)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		counts[word]++
	}
	return counts
}
`,
		"run-length": `package main

type Run struct {
	Value string
	Count int
}

func RunLengthEncode(items []string) []Run {
	out := []Run{}
	for _, item := range items {
		if len(out) > 0 && out[len(out)-1].Value == item {
			out[len(out)-1].Count++
			continue
		}
		out = append(out, Run{Value: item, Count: 1})
	}
	return out
}
`,
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			for _, x := range []struct {
				source string
				pass   bool
			}{{c.Source, false}, {solutions[c.ID], true}} {
				pass, detail, err := Grade(context.Background(), []byte(x.source), c.Function, c.Inputs, c.Expected)
				if err != nil || pass != x.pass {
					t.Errorf("expected pass=%t, got %t (%s), %v", x.pass, pass, detail, err)
				}
			}
		})
	}
}

// TestCatalogIncludesExpandedRepairCases pins the expanded built-in catalog:
// the original three cases plus the follow-up repair cases. Every built-in
// case must satisfy the documented limits (64 KiB source, 1 MiB per JSON
// vector array) with nonempty inputs/expected arrays paired by index, and
// IDs must be unique (LoadCases already rejects duplicates).
func TestCatalogIncludesExpandedRepairCases(t *testing.T) {
	cases, err := LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"normalize-label": true,
		"page-window":     true,
		"stable-unique":   true,
		"clamp-int":       true,
		"parse-cents":     true,
		"window-sums":     true,
		"count-words":     true,
		"run-length":      true,
	}
	if len(cases) < len(want) {
		t.Fatalf("catalog has %d cases, want at least %d", len(cases), len(want))
	}
	seen := make(map[string]bool, len(cases))
	for _, c := range cases {
		if seen[c.ID] {
			t.Fatalf("duplicate case ID %q", c.ID)
		}
		seen[c.ID] = true
		delete(want, c.ID)
		if err := c.validate(); err != nil {
			t.Errorf("%s: %v", c.ID, err)
		}
		if len(c.Source) > maxGradeSource {
			t.Errorf("%s: source %d bytes exceeds %d", c.ID, len(c.Source), maxGradeSource)
		}
		if len(c.Inputs) > maxGradeJSON || len(c.Expected) > maxGradeJSON {
			t.Errorf("%s: JSON vectors exceed %d bytes", c.ID, maxGradeJSON)
		}
		var in, out []json.RawMessage
		if err := json.Unmarshal(c.Inputs, &in); err != nil {
			t.Errorf("%s: inputs: %v", c.ID, err)
		}
		if err := json.Unmarshal(c.Expected, &out); err != nil {
			t.Errorf("%s: expected: %v", c.ID, err)
		}
		if len(in) == 0 || len(in) != len(out) {
			t.Errorf("%s: %d inputs paired with %d expected", c.ID, len(in), len(out))
		}
	}
	if len(want) > 0 {
		missing := make([]string, 0, len(want))
		for id := range want {
			missing = append(missing, id)
		}
		t.Fatalf("catalog missing cases %v (have %v)", missing, seen)
	}
}

func TestCaseFilesAndSelection(t *testing.T) {
	builtins, err := LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := builtins[0]
	c.ID = "local-case"
	write := func() string {
		path := filepath.Join(t.TempDir(), "case.json")
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := write()
	cases, err := LoadCases([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectCases(cases, []string{c.ID, builtins[0].ID})
	if err != nil || len(selected) != 2 || selected[0].ID != c.ID {
		t.Fatalf("selected %v, %v", selected, err)
	}
	all, err := SelectCases(cases, []string{"all"})
	if err != nil || len(all) != len(builtins)+1 {
		t.Fatalf("all: %v, %v", all, err)
	}
	for _, ids := range [][]string{{"missing"}, {c.ID, c.ID}, {"all", c.ID}} {
		if _, err := SelectCases(cases, ids); err == nil {
			t.Fatalf("accepted %v", ids)
		}
	}
	if _, err := LoadCases([]string{path, path}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate case: %v", err)
	}
	c.File = "../outside.go"
	if _, err := LoadCases([]string{write()}); err == nil {
		t.Fatal("accepted traversal")
	}
}
