package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

func TestContextSubcommand_ShowsInstructionInspector(t *testing.T) {
	// Isolate the user instruction file so a developer machine's
	// ~/.reflect/ZERO.md cannot leak in.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("context instructions"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	_ = os.Chdir(dir)
	defer os.Chdir(orig)

	for _, text := range []string{"/context", "/context show"} {
		m := &chatModel{}
		_, _ = (&contextSubcommand{}).Handle(m, nil, text)
		if len(m.messages) == 0 {
			t.Fatalf("%s produced no messages", text)
		}
		content := m.messages[len(m.messages)-1].content
		if !strings.Contains(content, "Loaded instruction files (1):") {
			t.Errorf("%s missing instruction inspector:\n%s", text, content)
		}
		if !strings.Contains(content, agentsPath) {
			t.Errorf("%s inspector missing loaded path %s:\n%s", text, agentsPath, content)
		}
	}
}

func TestContextSubcommand_ShowsHierarchyBudgetLine(t *testing.T) {
	// Isolate the user instruction file (see sibling tests) and pin the
	// session hierarchy budget so the usage line is exact.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
	t.Setenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES", "1000")

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("context instructions"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	_ = os.Chdir(dir)
	defer os.Chdir(orig)

	sess := engine.NewSession("test", "test-model", "system", nil)
	tools := sess.Tools()
	if tools == nil {
		t.Fatal("wired session must expose a ToolService")
	}
	if _, ok := tools.ClaimHierarchyInstruction(filepath.Join(dir, "AGENTS.md"), 400); !ok {
		t.Fatal("setup claim failed")
	}
	tools.SettleHierarchyInstruction(filepath.Join(dir, "AGENTS.md"), 400)

	want := "hierarchy session budget: 400 / 1000 bytes used (1 files delivered)"
	for _, text := range []string{"/context", "/context show"} {
		m := &chatModel{session: sess}
		_, _ = (&contextSubcommand{}).Handle(m, nil, text)
		if len(m.messages) == 0 {
			t.Fatalf("%s produced no messages", text)
		}
		content := m.messages[len(m.messages)-1].content
		if !strings.Contains(content, want) {
			t.Errorf("%s missing hierarchy budget line %q:\n%s", text, want, content)
		}
	}
}

func TestContextSubcommand_ShowsHierarchyRulesAndDeferredPrimary(t *testing.T) {
	// Isolate the user instruction file (see sibling test).
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Paths-scoped primary: deferred to on-demand delivery, NOT
	// startup-loaded, and the inspector must say so.
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("---\npaths:\n  - \"src/**\"\n---\nscoped primary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rulesDir := filepath.Join(dir, ".reflect", "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	baseRulePath := filepath.Join(rulesDir, "base.md")
	if err := os.WriteFile(baseRulePath, []byte("unscoped rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goRulePath := filepath.Join(rulesDir, "go.md")
	if err := os.WriteFile(goRulePath, []byte("---\npaths: [\"src/**/*.go\"]\n---\nscoped rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	_ = os.Chdir(dir)
	defer os.Chdir(orig)

	for _, text := range []string{"/context", "/context show"} {
		m := &chatModel{}
		_, _ = (&contextSubcommand{}).Handle(m, nil, text)
		if len(m.messages) == 0 {
			t.Fatalf("%s produced no messages", text)
		}
		content := m.messages[len(m.messages)-1].content

		// Startup section exists and is empty: the scoped primary
		// must not be claimed as startup-loaded.
		if !strings.Contains(content, "Loaded instruction files (0):") {
			t.Errorf("%s inspector must show (0) startup-loaded files for a scoped primary:\n%s", text, content)
		}
		// Hierarchy rules: unscoped at startup, scoped on-demand
		// with globs.
		if !strings.Contains(content, "Hierarchy rule files (2):") {
			t.Errorf("%s inspector missing hierarchy rule section:\n%s", text, content)
		}
		if !strings.Contains(content, baseRulePath+" ") || !strings.Contains(content, "[unscoped, startup-loaded]") {
			t.Errorf("%s inspector must list unscoped rule as startup-loaded:\n%s", text, content)
		}
		if !strings.Contains(content, goRulePath) || !strings.Contains(content, "[scoped, on-demand (paths: src/**/*.go)]") {
			t.Errorf("%s inspector must list scoped rule with its globs:\n%s", text, content)
		}
		// Scoped primary marked deferred.
		if !strings.Contains(content, "Deferred / scoped instruction files (1):") ||
			!strings.Contains(content, "[scoped primary, deferred/on-demand (paths: src/**)]") {
			t.Errorf("%s inspector must mark scoped primary deferred:\n%s", text, content)
		}
	}
}
