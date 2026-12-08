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
