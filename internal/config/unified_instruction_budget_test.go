package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadedByPath(t *testing.T, files []LoadedInstruction, path string) LoadedInstruction {
	t.Helper()
	for _, f := range files {
		if sameAbsPath(f.Path, path) {
			return f
		}
	}
	t.Fatalf("no loaded instruction for %s in %#v", path, files)
	return LoadedInstruction{}
}

func crossByName(t *testing.T, recs []CrossAgentInstruction, name string) CrossAgentInstruction {
	t.Helper()
	for _, r := range recs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no cross-agent record %s in %#v", name, recs)
	return CrossAgentInstruction{}
}

func unifiedIncludedTotal(inv InstructionInventory) int {
	total := 0
	for _, f := range inv.Startup {
		total += len(f.Content)
	}
	for _, r := range inv.CrossAgent {
		total += r.Injected
	}
	for _, f := range inv.GlobalRules.Files {
		total += len(f.Content)
	}
	return total
}

// Combined overflow across every startup source sheds lowest precedence
// first: user (tier 0), cross-agent in table order (tier 1), rules in
// filename order (tier 2) — project AGENTS (tier 3) stay intact.
func TestUnifiedInstructionBudget_ShedsLowestFirstAcrossSources(t *testing.T) {
	home := isolateUserInstructions(t)
	userPath := filepath.Join(home, ".reflect", "ZERO.md")
	writeInstructionFile(t, userPath, strings.Repeat("u", 8192))

	root := hierarchyRepo(t)
	rootAgents := filepath.Join(root, "AGENTS.md")
	writeInstructionFile(t, rootAgents, strings.Repeat("R", 8192))
	midDir := filepath.Join(root, "a")
	midAgents := filepath.Join(midDir, "AGENTS.md")
	writeInstructionFile(t, midAgents, strings.Repeat("M", 8192))
	leaf := filepath.Join(midDir, "b")
	leafAgents := filepath.Join(leaf, "AGENTS.md")
	writeInstructionFile(t, leafAgents, strings.Repeat("L", 8192))

	claudePath := filepath.Join(leaf, "CLAUDE.md")
	writeInstructionFile(t, claudePath, strings.Repeat("c", 8192))
	geminiPath := filepath.Join(leaf, "GEMINI.md")
	writeInstructionFile(t, geminiPath, strings.Repeat("g", 8192))

	aRulePath := filepath.Join(root, ".reflect", "rules", "a-rule.md")
	writeInstructionFile(t, aRulePath, strings.Repeat("r", 8192))
	bRulePath := filepath.Join(root, ".reflect", "rules", "b-rule.md")
	writeInstructionFile(t, bRulePath, strings.Repeat("s", 8192))

	// 8 files x 8 KiB = 64 KiB; the 32 KiB excess drops exactly the
	// user file, both cross-agent files, and the first rule.
	inv := LoadInstructionInventory(leaf)
	if got := unifiedIncludedTotal(inv); got != maxInstructionTotalSize {
		t.Fatalf("included total = %d, want unified cap %d", got, maxInstructionTotalSize)
	}

	user := loadedByPath(t, inv.Startup, userPath)
	if !user.User || !user.Dropped || !user.Truncated || user.Content != "" {
		t.Fatalf("user file must shed first, got %#v", user)
	}
	for _, p := range []string{rootAgents, midAgents, leafAgents} {
		f := loadedByPath(t, inv.Startup, p)
		if f.Dropped || f.Truncated || len(f.Content) != 8192 {
			t.Fatalf("project file %s must stay intact, got %#v", p, f)
		}
	}
	for _, name := range []string{"CLAUDE.md", "GEMINI.md"} {
		rec := crossByName(t, inv.CrossAgent, name)
		if !rec.Dropped || !rec.Truncated || rec.Injected != 0 || rec.Content != "" {
			t.Fatalf("cross-agent %s must be dropped by unified budget, got %#v", name, rec)
		}
	}
	aRule := loadedByPath(t, inv.GlobalRules.Files, aRulePath)
	if !aRule.Dropped || aRule.Content != "" {
		t.Fatalf("first rule must be dropped after cross-agent tier, got %#v", aRule)
	}
	bRule := loadedByPath(t, inv.GlobalRules.Files, bRulePath)
	if bRule.Dropped || bRule.Truncated || len(bRule.Content) != 8192 {
		t.Fatalf("second rule must stay intact, got %#v", bRule)
	}
	if strings.Contains(inv.GlobalRules.Text, aRulePath) {
		t.Fatalf("dropped rule must not render in GlobalRules.Text:\n%s", inv.GlobalRules.Text)
	}
	if !strings.Contains(inv.GlobalRules.Text, "Hierarchy instructions ("+bRulePath+")") {
		t.Fatalf("surviving rule must render in GlobalRules.Text:\n%s", inv.GlobalRules.Text)
	}

	// Inspector: final included bytes + dropped state per file.
	got := FormatInstructionInventory(inv)
	for _, want := range []string{
		fmt.Sprintf("- %s (8192 bytes) [user, dropped: 32KiB total cap (included 0 bytes)]", userPath),
		fmt.Sprintf("- %s (8192 bytes) [claude, dropped: 32KiB total cap (injected 0 bytes)]", claudePath),
		fmt.Sprintf("- %s (8192 bytes) [gemini, dropped: 32KiB total cap (injected 0 bytes)]", geminiPath),
		fmt.Sprintf("- %s (8192 bytes) [unscoped, dropped: 32KiB total cap (included 0 bytes)]", aRulePath),
		fmt.Sprintf("- %s (8192 bytes) [unscoped, startup-loaded]", bRulePath),
		fmt.Sprintf("- %s (8192 bytes)\n", leafAgents),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("inspector missing %q:\n%s", want, got)
		}
	}

	// Prompt: survivors injected, dropped sources absent, combined
	// warning names cross-agent + rule drops in shed order.
	orig, _ := os.Getwd()
	if err := os.Chdir(leaf); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()
	ctx := BuildDeferredContextWithDirs(nil)
	for _, want := range []string{
		strings.Repeat("R", 100), strings.Repeat("M", 100), strings.Repeat("L", 100), strings.Repeat("s", 100),
		"[WARNING: instruction files dropped due to the 32KiB total instruction cap: " +
			claudePath + ", " + geminiPath + ", " + aRulePath + "]",
	} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("prompt missing %q", want[:min(len(want), 80)])
		}
	}
	for _, unwanted := range []string{
		"## User guidelines", "Cross-agent instructions (CLAUDE.md)", "Cross-agent instructions (GEMINI.md)",
	} {
		if strings.Contains(ctx, unwanted) {
			t.Fatalf("prompt must not inject dropped source %q", unwanted)
		}
	}
}

// Deeper overflow that reaches the project AGENTS tier sheds the root
// (general) file before deeper (more specific) files.
func TestUnifiedInstructionBudget_ShedsRootAgentsBeforeLeaf(t *testing.T) {
	home := isolateUserInstructions(t)
	userPath := filepath.Join(home, ".reflect", "ZERO.md")
	writeInstructionFile(t, userPath, strings.Repeat("u", 8192))

	root := hierarchyRepo(t)
	levels := []string{root}
	for _, name := range []string{"l1", "l2", "l3", "l4"} {
		levels = append(levels, filepath.Join(levels[len(levels)-1], name))
	}
	agentsPaths := make([]string, 0, len(levels))
	for i, dir := range levels {
		p := filepath.Join(dir, "AGENTS.md")
		writeInstructionFile(t, p, strings.Repeat(string(rune('A'+i)), 8192))
		agentsPaths = append(agentsPaths, p)
	}
	leaf := levels[len(levels)-1]

	writeInstructionFile(t, filepath.Join(leaf, "CLAUDE.md"), strings.Repeat("c", 8192))
	writeInstructionFile(t, filepath.Join(leaf, "GEMINI.md"), strings.Repeat("g", 8192))
	writeInstructionFile(t, filepath.Join(root, ".reflect", "rules", "a-rule.md"), strings.Repeat("r", 8192))
	writeInstructionFile(t, filepath.Join(root, ".reflect", "rules", "b-rule.md"), strings.Repeat("s", 8192))

	// 10 files x 8 KiB = 80 KiB; excess 48 KiB = 6 files: user, both
	// cross-agent, both rules, and the root AGENTS file.
	inv := LoadInstructionInventory(leaf)
	if got := unifiedIncludedTotal(inv); got != maxInstructionTotalSize {
		t.Fatalf("included total = %d, want unified cap %d", got, maxInstructionTotalSize)
	}
	rootAgents := loadedByPath(t, inv.Startup, agentsPaths[0])
	if rootAgents.Dropped != true || rootAgents.Content != "" {
		t.Fatalf("root AGENTS must shed before deeper files, got %#v", rootAgents)
	}
	for _, p := range agentsPaths[1:] {
		f := loadedByPath(t, inv.Startup, p)
		if f.Dropped || f.Truncated || len(f.Content) != 8192 {
			t.Fatalf("deeper AGENTS %s must stay intact, got %#v", p, f)
		}
	}
	for _, f := range inv.GlobalRules.Files {
		if !f.Dropped {
			t.Fatalf("all rules must shed before AGENTS tier, got %#v", f)
		}
	}
	if got := FormatInstructionInventory(inv); !strings.Contains(got,
		fmt.Sprintf("- %s (8192 bytes) [dropped: 32KiB total cap (included 0 bytes)]", agentsPaths[0])) {
		t.Fatalf("inspector must mark dropped root AGENTS:\n%s", got)
	}
}

// When the excess is smaller than the boundary file, only that file is
// truncated (to its final included bytes); higher tiers stay intact.
func TestUnifiedInstructionBudget_PartialTruncationAtBoundary(t *testing.T) {
	home := isolateUserInstructions(t)
	writeInstructionFile(t, filepath.Join(home, ".reflect", "ZERO.md"), strings.Repeat("u", 8192))

	root := hierarchyRepo(t)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("R", 8192))
	leaf := filepath.Join(root, "leaf")
	writeInstructionFile(t, filepath.Join(leaf, "AGENTS.md"), strings.Repeat("L", 8192))
	claudePath := filepath.Join(leaf, "CLAUDE.md")
	writeInstructionFile(t, claudePath, strings.Repeat("c", 8192))
	writeInstructionFile(t, filepath.Join(leaf, "GEMINI.md"), strings.Repeat("g", 4096))
	writeInstructionFile(t, filepath.Join(root, ".reflect", "rules", "rule.md"), strings.Repeat("r", 8192))

	// Total 45056 bytes; excess 12288 = user (8192, dropped) + 4096
	// trimmed from CLAUDE.md, the boundary cross-agent file.
	inv := LoadInstructionInventory(leaf)
	if got := unifiedIncludedTotal(inv); got != maxInstructionTotalSize {
		t.Fatalf("included total = %d, want unified cap %d", got, maxInstructionTotalSize)
	}
	claude := crossByName(t, inv.CrossAgent, "CLAUDE.md")
	if claude.Dropped || !claude.Truncated || claude.Injected != 4096 || len(claude.Content) != 4096 {
		t.Fatalf("boundary CLAUDE.md must truncate to 4096 injected bytes, got %+v", claude)
	}
	gemini := crossByName(t, inv.CrossAgent, "GEMINI.md")
	if gemini.Dropped || gemini.Truncated || gemini.Injected != 4096 {
		t.Fatalf("GEMINI.md above the boundary must stay intact, got %+v", gemini)
	}
	for _, f := range inv.GlobalRules.Files {
		if f.Dropped || f.Truncated || len(f.Content) != 8192 {
			t.Fatalf("rule above boundary must stay intact, got %#v", f)
		}
	}
	for _, f := range inv.Startup {
		if f.User {
			if !f.Dropped {
				t.Fatalf("user file must be dropped first, got %#v", f)
			}
			continue
		}
		if f.Dropped || f.Truncated {
			t.Fatalf("project file must stay intact, got %#v", f)
		}
	}

	got := FormatInstructionInventory(inv)
	want := fmt.Sprintf("- %s (8192 bytes) [claude, startup-loaded, truncated (injected 4096 bytes)]", claudePath)
	if !strings.Contains(got, want) {
		t.Fatalf("inspector missing %q:\n%s", want, got)
	}
}

// Per-file caps (AGENTS 8 KiB, cross-agent 10 KiB, rules 8 KiB) still
// apply before the unified total, and shed nothing when the post-cap
// sum fits the total.
func TestUnifiedInstructionBudget_PerFileCapsStillEnforced(t *testing.T) {
	isolateUserInstructions(t)
	root := hierarchyRepo(t)

	agentsPath := filepath.Join(root, "AGENTS.md")
	writeInstructionFile(t, agentsPath, strings.Repeat("A", 9000))
	claudePath := filepath.Join(root, "CLAUDE.md")
	writeInstructionFile(t, claudePath, strings.Repeat("c", 11000)+"\nTAIL-MARKER\n")
	rulePath := filepath.Join(root, ".reflect", "rules", "big.md")
	writeInstructionFile(t, rulePath, strings.Repeat("r", 9000))

	inv := LoadInstructionInventory(root)

	agents := loadedByPath(t, inv.Startup, agentsPath)
	if agents.Bytes != 9000 || !agents.Truncated || agents.Dropped || len(agents.Content) != maxInstructionFileSize {
		t.Fatalf("AGENTS per-file cap = %#v, want truncated to %d, not dropped", agents, maxInstructionFileSize)
	}
	claude := crossByName(t, inv.CrossAgent, "CLAUDE.md")
	if !claude.Truncated || claude.Dropped || claude.Injected != maxAgentsMDSize || strings.Contains(claude.Content, "TAIL-MARKER") {
		t.Fatalf("cross-agent per-file cap = %+v, want injected %d of %d bytes, not dropped", claude, maxAgentsMDSize, claude.Bytes)
	}
	rule := loadedByPath(t, inv.GlobalRules.Files, rulePath)
	if !rule.Truncated || rule.Dropped || !strings.HasPrefix(rule.Content, strings.Repeat("r", MaxHierarchyFileBytes)) {
		t.Fatalf("rule per-file cap = %#v (content len %d), want truncated at %d bytes", rule, len(rule.Content), MaxHierarchyFileBytes)
	}
	if total := unifiedIncludedTotal(inv); total > maxInstructionTotalSize {
		t.Fatalf("post-cap total %d must fit unified cap %d", total, maxInstructionTotalSize)
	}

	got := FormatInstructionInventory(inv)
	for _, want := range []string{
		fmt.Sprintf("- %s (9000 bytes) [truncated (included %d bytes)]", agentsPath, maxInstructionFileSize),
		fmt.Sprintf("- %s (%d bytes) [claude, startup-loaded, truncated (injected %d bytes)]", claudePath, claude.Bytes, maxAgentsMDSize),
		fmt.Sprintf("- %s (9000 bytes) [unscoped, startup-loaded, truncated (included %d bytes)]", rulePath, len(rule.Content)),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("inspector missing %q:\n%s", want, got)
		}
	}
}

// Under the unified budget every source is injected exactly as before:
// contents, flags, rendering, and emission order are unchanged, and
// the user file still appears exactly once (also with extra dirs).
func TestUnifiedInstructionBudget_UnderBudgetIdentity(t *testing.T) {
	home := isolateUserInstructions(t)
	userPath := filepath.Join(home, ".reflect", "ZERO.md")
	writeInstructionFile(t, userPath, "user body\n")

	root := hierarchyRepo(t)
	rootAgents := filepath.Join(root, "AGENTS.md")
	writeInstructionFile(t, rootAgents, "root agents\n")
	leaf := filepath.Join(root, "leaf")
	leafAgents := filepath.Join(leaf, "AGENTS.md")
	writeInstructionFile(t, leafAgents, "leaf agents\n")
	writeInstructionFile(t, filepath.Join(leaf, "CLAUDE.md"), "claude body\n")
	writeInstructionFile(t, filepath.Join(leaf, "GEMINI.md"), "gemini body\n")
	rulePath := filepath.Join(root, ".reflect", "rules", "base.md")
	writeInstructionFile(t, rulePath, "base rule\n")

	inv := LoadInstructionInventory(leaf)
	if total := unifiedIncludedTotal(inv); total >= maxInstructionTotalSize {
		t.Fatalf("fixture must be under budget, total = %d", total)
	}
	wantContents := map[string]string{
		userPath: "user body\n", rootAgents: "root agents\n", leafAgents: "leaf agents\n",
	}
	for path, want := range wantContents {
		f := loadedByPath(t, inv.Startup, path)
		if f.Content != want || f.Truncated || f.Dropped {
			t.Fatalf("startup %s = %#v, want intact %q", path, f, want)
		}
	}
	for _, rec := range inv.CrossAgent {
		if rec.Truncated || rec.Dropped || rec.Injected != rec.Bytes || rec.Injected != len(rec.Content) {
			t.Fatalf("cross-agent %s changed under budget: %+v", rec.Name, rec)
		}
	}
	rule := loadedByPath(t, inv.GlobalRules.Files, rulePath)
	if rule.Content != "base rule\n" || rule.Truncated || rule.Dropped {
		t.Fatalf("rule changed under budget: %#v", rule)
	}
	// Rules text re-rendered after the (no-op) unified pass must equal
	// the pre-change formatter output byte for byte.
	wantRuleText := fmt.Sprintf("Hierarchy instructions (%s):\nbase rule", rulePath)
	if inv.GlobalRules.Text != wantRuleText {
		t.Fatalf("GlobalRules.Text = %q, want %q", inv.GlobalRules.Text, wantRuleText)
	}
	if old := FormatLoadedInstructions(inv.GlobalRules.Files, DefaultHierarchyBudgetBytes); old != inv.GlobalRules.Text {
		t.Fatalf("under-budget rules text drifted from old rendering: got %q want %q", inv.GlobalRules.Text, old)
	}

	orig, _ := os.Getwd()
	if err := os.Chdir(leaf); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()
	ctx := BuildDeferredContextWithDirs(nil)

	wantStartup := strings.Join([]string{
		fmt.Sprintf("## User guidelines (%s)\n\nPersonal preference across projects; project guidelines below take precedence on conflict.\n\nuser body\n", userPath),
		fmt.Sprintf("## Project guidelines (%s)\n\nroot agents\n", rootAgents),
		fmt.Sprintf("## Project guidelines (%s)\n\nleaf agents\n", leafAgents),
	}, "\n\n")
	for _, want := range []string{
		wantStartup,
		wantRuleText,
		"Cross-agent instructions (CLAUDE.md):\nclaude body\n",
		"Cross-agent instructions (GEMINI.md):\ngemini body\n",
	} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("prompt missing under-budget block %q", want[:min(len(want), 80)])
		}
	}
	if strings.Contains(ctx, "32KiB total instruction cap") || strings.Contains(ctx, "[WARNING: instruction file truncated") {
		t.Fatalf("under-budget prompt must carry no cap warnings:\n%s", ctx)
	}
	// Emission order unchanged: user < root < leaf < rules < cross-agent.
	order := []string{"user body", "root agents", "leaf agents", "base rule", "claude body", "gemini body"}
	prev := -1
	for _, marker := range order {
		idx := strings.Index(ctx, marker)
		if idx < 0 || idx <= prev {
			t.Fatalf("prompt emission order broken at %q (idx %d after %d)", marker, idx, prev)
		}
		prev = idx
	}

	// User-file dedup preserved with additional directories.
	extra := t.TempDir()
	makeGitRoot(t, extra)
	writeInstructionFile(t, filepath.Join(extra, "AGENTS.md"), "extra agents\n")
	ctxExtra := BuildDeferredContextWithDirs([]string{extra})
	if n := strings.Count(ctxExtra, "## User guidelines"); n != 1 {
		t.Fatalf("user guidelines sections = %d, want exactly 1 (dedup):\n%s", n, ctxExtra)
	}
	if !strings.Contains(ctxExtra, "extra agents\n") {
		t.Fatalf("extra directory instructions missing:\n%s", ctxExtra)
	}
}
