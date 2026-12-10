package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstructionInventoryScopedPrimaryDeferredAndRules(t *testing.T) {
	isolateUserInstructions(t)
	root := hierarchyRepo(t)

	primaryContent := "---\npaths:\n  - \"src/**\"\n---\nSCOPED-PRIMARY-MARKER\n"
	baseRuleContent := "BASE-RULE-MARKER\n"
	goRuleContent := "---\npaths:\n  - \"src/**/*.go\"\n---\nGO-RULE-MARKER\n"
	writeHierarchyFile(t, filepath.Join(root, "AGENTS.md"), primaryContent)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "base.md"), baseRuleContent)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"), goRuleContent)

	inv := LoadInstructionInventory(root)

	// Startup classification: scoped primary is NOT startup-loaded.
	primaryPath := filepath.Join(root, "AGENTS.md")
	for _, f := range inv.Startup {
		if sameAbsPath(f.Path, primaryPath) {
			t.Fatalf("scoped primary must not be in Startup, got %#v", inv.Startup)
		}
	}
	if len(inv.Startup) != 0 {
		t.Fatalf("expected no startup instruction files, got %#v", inv.Startup)
	}
	// Deferred: scoped primary with its globs, marked primary.
	if !inv.PrimaryScoped {
		t.Fatal("expected PrimaryScoped=true")
	}
	if !sameAbsPath(inv.PrimaryPath, primaryPath) {
		t.Fatalf("PrimaryPath = %q, want %q", inv.PrimaryPath, primaryPath)
	}
	if len(inv.Deferred) != 1 || !sameAbsPath(inv.Deferred[0].Path, primaryPath) {
		t.Fatalf("expected deferred scoped primary, got %#v", inv.Deferred)
	}
	if len(inv.Deferred[0].Paths) != 1 || inv.Deferred[0].Paths[0] != "src/**" {
		t.Fatalf("deferred primary globs = %v, want [src/**]", inv.Deferred[0].Paths)
	}

	// Rules: unscoped base.md is the GlobalRules (startup) file; the
	// scoped go.md is on-demand only.
	baseRulePath := filepath.Join(root, ".reflect", "rules", "base.md")
	goRulePath := filepath.Join(root, ".reflect", "rules", "go.md")
	if len(inv.GlobalRules.Files) != 1 || !sameAbsPath(inv.GlobalRules.Files[0].Path, baseRulePath) {
		t.Fatalf("GlobalRules files = %#v, want only base.md", inv.GlobalRules.Files)
	}
	if len(inv.HierarchyRules) != 2 {
		t.Fatalf("expected 2 hierarchy rules, got %#v", inv.HierarchyRules)
	}
	if inv.HierarchyRules[0].Scoped || !sameAbsPath(inv.HierarchyRules[0].Path, baseRulePath) {
		t.Fatalf("first rule should be unscoped base.md, got %#v", inv.HierarchyRules[0])
	}
	if !inv.HierarchyRules[1].Scoped || !sameAbsPath(inv.HierarchyRules[1].Path, goRulePath) ||
		len(inv.HierarchyRules[1].Patterns) != 1 || inv.HierarchyRules[1].Patterns[0] != "src/**/*.go" {
		t.Fatalf("second rule should be scoped go.md with globs, got %#v", inv.HierarchyRules[1])
	}

	// Snapshot: exact inspector rendering.
	want := fmt.Sprintf(
		"Loaded instruction files (0):\n\n"+
			"Hierarchy rule files (2):\n"+
			"- %s (%d bytes) [unscoped, startup-loaded]\n"+
			"- %s (%d bytes) [scoped, on-demand (paths: src/**/*.go)]\n\n"+
			"Deferred / scoped instruction files (1):\n"+
			"- %s (%d bytes) [scoped primary, deferred/on-demand (paths: src/**)]",
		baseRulePath, len(baseRuleContent),
		goRulePath, len(goRuleContent),
		primaryPath, len(primaryContent),
	)
	if got := FormatInstructionInventory(inv); got != want {
		t.Fatalf("inspector snapshot mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// Cross-check against the real prompt path: startup context must
	// contain the unscoped rule only — never the scoped primary or
	// the scoped rule.
	orig, _ := os.Getwd()
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()
	ctx := BuildDeferredContextWithDirs(nil)
	if !strings.Contains(ctx, "BASE-RULE-MARKER") {
		t.Fatalf("startup prompt must include unscoped rule: %q", ctx)
	}
	if strings.Contains(ctx, "SCOPED-PRIMARY-MARKER") {
		t.Fatalf("startup prompt must exclude scoped primary: %q", ctx)
	}
	if strings.Contains(ctx, "GO-RULE-MARKER") {
		t.Fatalf("startup prompt must exclude scoped rule: %q", ctx)
	}
}

func TestInstructionInventoryUnscopedPrimaryAndRuleAtStartup(t *testing.T) {
	isolateUserInstructions(t)
	root := hierarchyRepo(t)

	primaryContent := "ROOT-PRIMARY\n"
	ruleContent := "BASE-RULE\n"
	writeHierarchyFile(t, filepath.Join(root, "AGENTS.md"), primaryContent)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "base.md"), ruleContent)

	inv := LoadInstructionInventory(root)
	primaryPath := filepath.Join(root, "AGENTS.md")
	rulePath := filepath.Join(root, ".reflect", "rules", "base.md")

	if inv.PrimaryScoped {
		t.Fatal("unscoped primary must not report scoped")
	}
	if len(inv.Startup) != 1 || !sameAbsPath(inv.Startup[0].Path, primaryPath) {
		t.Fatalf("expected primary in Startup, got %#v", inv.Startup)
	}
	if len(inv.Deferred) != 0 {
		t.Fatalf("expected no deferred files, got %#v", inv.Deferred)
	}
	if len(inv.GlobalRules.Files) != 1 || !sameAbsPath(inv.GlobalRules.Files[0].Path, rulePath) {
		t.Fatalf("expected unscoped rule in GlobalRules, got %#v", inv.GlobalRules.Files)
	}

	want := fmt.Sprintf(
		"Loaded instruction files (1):\n"+
			"- %s (%d bytes)\n\n"+
			"Hierarchy rule files (1):\n"+
			"- %s (%d bytes) [unscoped, startup-loaded]",
		primaryPath, len(primaryContent),
		rulePath, len(ruleContent),
	)
	got := FormatInstructionInventory(inv)
	if got != want {
		t.Fatalf("inspector snapshot mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "Deferred") {
		t.Fatalf("unscoped fixture must have no deferred section:\n%s", got)
	}
}

func TestInstructionInventoryEmpty(t *testing.T) {
	isolateUserInstructions(t)
	root := hierarchyRepo(t)

	inv := LoadInstructionInventory(root)
	if got := FormatInstructionInventory(inv); got != "No instruction files loaded." {
		t.Fatalf("empty inventory = %q", got)
	}
	// Repository with only a scoped rule still renders a hierarchy
	// section (and no phantom startup/deferred entries).
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO\n")
	got := FormatInstructionInventory(LoadInstructionInventory(root))
	if !strings.Contains(got, "Hierarchy rule files (1):") || !strings.Contains(got, "scoped, on-demand (paths: **/*.go)") {
		t.Fatalf("scoped-only inventory missing rule section:\n%s", got)
	}
	if strings.Contains(got, "Deferred / scoped") {
		t.Fatalf("scoped-only rule fixture must have no deferred section:\n%s", got)
	}
}
