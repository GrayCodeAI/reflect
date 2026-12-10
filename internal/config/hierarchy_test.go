package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHierarchyFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hierarchyRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestHierarchyPathsScopedRuleHitMiss(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths:\n  - \"src/**/*.go\"\n---\nGO-RULE-MARKER\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "md.md"),
		"---\npaths: [\"*.md\"]\n---\nMD-RULE-MARKER\n")

	hit := HierarchyForPath(root, filepath.Join(root, "src", "a", "b.go"), HierarchyOptions{})
	if !strings.Contains(hit.Text, "GO-RULE-MARKER") {
		t.Fatalf("expected go rule on src hit, got %q", hit.Text)
	}
	if strings.Contains(hit.Text, "MD-RULE-MARKER") {
		t.Fatalf("md rule must not fire for .go access: %q", hit.Text)
	}

	miss := HierarchyForPath(root, filepath.Join(root, "docs", "readme.txt"), HierarchyOptions{})
	if strings.Contains(miss.Text, "GO-RULE-MARKER") {
		t.Fatalf("go rule must not fire on docs/readme.txt: %q", miss.Text)
	}

	md := HierarchyForPath(root, filepath.Join(root, "docs", "guide.md"), HierarchyOptions{})
	if !strings.Contains(md.Text, "MD-RULE-MARKER") {
		t.Fatalf("slashless *.md should match basename at any depth: %q", md.Text)
	}
}

func TestHierarchySubtreeAgentsMD(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, "AGENTS.md"), "ROOT-PRIMARY\n")
	writeHierarchyFile(t, filepath.Join(root, "sub", "AGENTS.md"), "SUBTREE-MARKER\n")

	res := HierarchyForPath(root, filepath.Join(root, "sub", "file.go"), HierarchyOptions{})
	if !strings.Contains(res.Text, "SUBTREE-MARKER") {
		t.Fatalf("expected subtree AGENTS.md: %q", res.Text)
	}
	if strings.Contains(res.Text, "ROOT-PRIMARY") {
		t.Fatalf("primary AGENTS.md must be excluded (already in startup prompt): %q", res.Text)
	}

	other := HierarchyForPath(root, filepath.Join(root, "other", "file.go"), HierarchyOptions{})
	if strings.Contains(other.Text, "SUBTREE-MARKER") {
		t.Fatalf("subtree AGENTS.md must not leak outside its directory: %q", other.Text)
	}
}

func TestHierarchyScopedPrimaryAgentsMD(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, "AGENTS.md"),
		"---\npaths:\n  - \"src/**\"\n---\nSCOPED-PRIMARY-MARKER\n")

	if !PrimaryAgentsMDPathScoped(root) {
		t.Fatal("expected primary AGENTS.md to report scoped")
	}
	hit := HierarchyForPath(root, filepath.Join(root, "src", "main.go"), HierarchyOptions{})
	if !strings.Contains(hit.Text, "SCOPED-PRIMARY-MARKER") {
		t.Fatalf("scoped primary should load on matching access: %q", hit.Text)
	}
	miss := HierarchyForPath(root, filepath.Join(root, "docs", "x.txt"), HierarchyOptions{})
	if strings.Contains(miss.Text, "SCOPED-PRIMARY-MARKER") {
		t.Fatalf("scoped primary must not load on non-matching access: %q", miss.Text)
	}

	// Startup prompt must exclude the scoped primary.
	orig, _ := os.Getwd()
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()
	ctx := BuildDeferredContextWithDirs(nil)
	if strings.Contains(ctx, "SCOPED-PRIMARY-MARKER") {
		t.Fatalf("startup context must exclude paths-scoped primary: %q", ctx)
	}
}

func TestHierarchyImportDepthCap(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "chain.md"),
		"---\npaths: [\"**/*.go\"]\n---\n@import l1.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "l1.md"), "L1\n@import l2.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "l2.md"), "L2\n@import l3.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "l3.md"), "L3\n@import l4.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "l4.md"), "L4-SHOULD-NOT-APPEAR\n")

	res := HierarchyForPath(root, filepath.Join(root, "main.go"), HierarchyOptions{})
	if !strings.Contains(res.Text, "L1") || !strings.Contains(res.Text, "L3") {
		t.Fatalf("expected imports within depth cap: %q", res.Text)
	}
	if strings.Contains(res.Text, "L4-SHOULD-NOT-APPEAR") {
		t.Fatalf("import beyond depth cap must be skipped: %q", res.Text)
	}
	if !strings.Contains(res.Text, "depth exceeded") {
		t.Fatalf("expected depth-exceeded marker: %q", res.Text)
	}
}

func TestHierarchyImportCycle(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "cyc.md"),
		"---\npaths: [\"**/*.go\"]\n---\n@import a.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "a.md"), "A-CONTENT\n@import b.md\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "b.md"), "B-CONTENT\n@import a.md\n")

	res := HierarchyForPath(root, filepath.Join(root, "main.go"), HierarchyOptions{}) // must terminate
	if !strings.Contains(res.Text, "A-CONTENT") || !strings.Contains(res.Text, "B-CONTENT") {
		t.Fatalf("expected cycle members' content once: %q", res.Text)
	}
	if !strings.Contains(res.Text, "cycle") {
		t.Fatalf("expected cycle marker: %q", res.Text)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "cycle") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected cycle warning, got %v", res.Warnings)
	}
}

func TestHierarchyExternalImportApproval(t *testing.T) {
	root := hierarchyRepo(t)
	outside := filepath.Join(filepath.Dir(root), "outside-secret.md")
	writeHierarchyFile(t, outside, "EXTERNAL-SECRET\n")
	rel, err := filepath.Rel(filepath.Join(root, ".reflect", "rules"), outside)
	if err != nil {
		t.Fatal(err)
	}
	rel = filepath.ToSlash(rel)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "ext.md"),
		"---\npaths: [\"**/*.go\"]\n---\n@import "+rel+"\n")

	denied := HierarchyForPath(root, filepath.Join(root, "main.go"), HierarchyOptions{})
	if strings.Contains(denied.Text, "EXTERNAL-SECRET") {
		t.Fatalf("external import must be denied by default: %q", denied.Text)
	}
	if !strings.Contains(denied.Text, "external, not approved") {
		t.Fatalf("expected denied marker: %q", denied.Text)
	}

	allowed := HierarchyForPath(root, filepath.Join(root, "main.go"), HierarchyOptions{
		ApproveExternalImport: func(absPath string) bool { return true },
	})
	if !strings.Contains(allowed.Text, "EXTERNAL-SECRET") {
		t.Fatalf("approved external import should be inlined: %q", allowed.Text)
	}
}

func TestHierarchyMissingImportWarns(t *testing.T) {
	root := hierarchyRepo(t)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "miss.md"),
		"---\npaths: [\"**/*.go\"]\n---\nBEFORE\n@import nope.md\nAFTER\n")

	res := HierarchyForPath(root, filepath.Join(root, "main.go"), HierarchyOptions{})
	if !strings.Contains(res.Text, "BEFORE") || !strings.Contains(res.Text, "AFTER") {
		t.Fatalf("missing import must not fail the load: %q", res.Text)
	}
	if !strings.Contains(res.Text, "missing") {
		t.Fatalf("expected missing-import marker: %q", res.Text)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "missing") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected missing warning, got %v", res.Warnings)
	}
}

func TestHierarchyFormatToggleExcludesFormat(t *testing.T) {
	dir := t.TempDir()
	writeHierarchyFile(t, filepath.Join(dir, "CLAUDE.md"), "claude body\n")
	writeHierarchyFile(t, filepath.Join(dir, "GEMINI.md"), "gemini body\n")

	all := loadCrossAgentInstructionsWithSettings(dir, Settings{})
	joined := strings.Join(all, "\n")
	if !strings.Contains(joined, "claude body") || !strings.Contains(joined, "gemini body") {
		t.Fatalf("default settings must load all formats: %q", joined)
	}

	off := loadCrossAgentInstructionsWithSettings(dir, Settings{
		InstructionFormats: map[string]bool{"claude": false},
	})
	joinedOff := strings.Join(off, "\n")
	if strings.Contains(joinedOff, "claude body") {
		t.Fatalf("claude format disabled must be excluded: %q", joinedOff)
	}
	if !strings.Contains(joinedOff, "gemini body") {
		t.Fatalf("other formats must remain: %q", joinedOff)
	}
}

func TestHierarchyBudgetTruncation(t *testing.T) {
	root := hierarchyRepo(t)
	long := strings.Repeat("x", 4000)
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "a.md"), "A-RULE\n"+long+"\n")
	writeHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "b.md"), "B-RULE\n"+long+"\n")

	res := GlobalRules(root, HierarchyOptions{BudgetBytes: 512})
	if !strings.Contains(res.Text, "truncated to budget") {
		t.Fatalf("expected budget truncation marker: %q", res.Text[:min(len(res.Text), 200)])
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "budget") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected budget warning, got %v", res.Warnings)
	}
	if len(res.Files) != 2 {
		t.Fatalf("budget truncation must not drop file inventory, got %d files", len(res.Files))
	}
}

func TestFormatLoadedInstructionsWithReportExact(t *testing.T) {
	files := []LoadedInstruction{
		{Path: "/a.md", Content: strings.Repeat("a", 100)},
		{Path: "/b.md", Content: strings.Repeat("b", 100)},
		{Path: "/c.md", Content: strings.Repeat("c", 100)},
	}
	blockA := len(hierarchyBlock(files[0]))
	blockB := len(hierarchyBlock(files[1]))

	// Budget fits A plus its separator plus exactly 50 bytes of B: B is
	// partially delivered and C is truncated away entirely (0 bytes).
	budget := blockA + 1 + 50
	got := FormatLoadedInstructionsWithReport(files, budget)
	if want := FormatLoadedInstructions(files, budget); got.Text != want {
		t.Fatalf("report text must be byte-identical to legacy formatter:\n got %q\nwant %q", got.Text, want)
	}
	if len(got.Delivered) != 3 {
		t.Fatalf("delivered entries = %d, want 3", len(got.Delivered))
	}
	if d := got.Delivered[0]; d.Path != "/a.md" || d.BlockBytes != blockA || d.DeliveredBytes != blockA || !d.FullyDelivered {
		t.Fatalf("A delivered entry = %+v, want full %d bytes", d, blockA)
	}
	if d := got.Delivered[1]; d.Path != "/b.md" || d.BlockBytes != blockB || d.DeliveredBytes != 50 || d.FullyDelivered {
		t.Fatalf("B delivered entry = %+v, want partial 50 of %d bytes", d, blockB)
	}
	if d := got.Delivered[2]; d.Path != "/c.md" || d.BlockBytes == 0 || d.DeliveredBytes != 0 || d.FullyDelivered {
		t.Fatalf("C delivered entry = %+v, want truncated away (0 bytes)", d)
	}
	sum := 0
	for _, d := range got.Delivered {
		sum += d.DeliveredBytes
	}
	if sum != blockA+50 {
		t.Fatalf("delivered sum = %d, want exact %d", sum, blockA+50)
	}

	// Exact-fit boundary: budget ending exactly at B's last byte delivers
	// B in full; C then starts past the budget and is truncated away.
	budget = blockA + 1 + blockB
	got = FormatLoadedInstructionsWithReport(files, budget)
	if d := got.Delivered[1]; d.DeliveredBytes != blockB || !d.FullyDelivered {
		t.Fatalf("exact-fit B = %+v, want full %d bytes", d, blockB)
	}
	if d := got.Delivered[2]; d.DeliveredBytes != 0 {
		t.Fatalf("exact-fit C = %+v, want 0 bytes", d)
	}

	// Zero budget means the default per-call budget (legacy behaviour):
	// small files all deliver in full and nothing is truncated.
	got = FormatLoadedInstructionsWithReport(files, 0)
	for i, d := range got.Delivered {
		if d.DeliveredBytes != d.BlockBytes || !d.FullyDelivered {
			t.Fatalf("default-budget file %d = %+v, want fully delivered", i, d)
		}
	}
	if strings.Contains(got.Text, "truncated to budget") {
		t.Fatalf("default-budget text must not truncate small files: %q", got.Text)
	}
}

func TestHierarchySessionBudgetFromEnv(t *testing.T) {
	if got := DefaultHierarchySessionBudgetBytes; got != 256<<10 {
		t.Fatalf("session budget = %d, want 256 KiB", got)
	}
	if got, want := DefaultHierarchySessionBudgetBytes, 8*DefaultHierarchyBudgetBytes; got != want {
		t.Fatalf("session budget = %d, want 8x the %d-byte per-call budget", got, DefaultHierarchyBudgetBytes)
	}
	if HierarchyPartialClaimThresholdBytes != MaxHierarchyFileBytes {
		t.Fatalf("partial threshold = %d, want tied to MaxHierarchyFileBytes %d",
			HierarchyPartialClaimThresholdBytes, MaxHierarchyFileBytes)
	}
	cases := []struct {
		env  string
		want int
	}{
		{"", DefaultHierarchySessionBudgetBytes},
		{"   ", DefaultHierarchySessionBudgetBytes},
		{"abc", DefaultHierarchySessionBudgetBytes},
		{"12.5", DefaultHierarchySessionBudgetBytes},
		{"0", DefaultHierarchySessionBudgetBytes},
		{"-100", DefaultHierarchySessionBudgetBytes},
		{"999999999999999999999999", DefaultHierarchySessionBudgetBytes},
		{"1024", 1024},
		{" 2048 ", 2048},
		{"65536", 65536},
	}
	for _, tc := range cases {
		t.Setenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES", tc.env)
		if got := HierarchySessionBudgetBytesFromEnv(); got != tc.want {
			t.Errorf("env %q: got %d, want %d", tc.env, got, tc.want)
		}
	}
}

func TestParsePathsFrontmatterForms(t *testing.T) {
	patterns, body, scoped := parsePathsFrontmatter("---\npaths:\n  - \"src/**\"\n  - '*.md'\n---\nBODY\n")
	if !scoped || len(patterns) != 2 || patterns[0] != "src/**" {
		t.Fatalf("block list: patterns=%v scoped=%v", patterns, scoped)
	}
	if !strings.Contains(body, "BODY") {
		t.Fatalf("body: %q", body)
	}

	patterns, _, scoped = parsePathsFrontmatter("---\npaths: [\"a/**\", \"b/*.go\"]\n---\nBODY\n")
	if !scoped || len(patterns) != 2 {
		t.Fatalf("inline list: patterns=%v scoped=%v", patterns, scoped)
	}

	_, body, scoped = parsePathsFrontmatter("---\ndescription: hi\nglobs: \"*.go\"\nalwaysApply: true\n---\nBODY\n")
	if scoped {
		t.Fatal("globs:/alwaysApply: frontmatter must stay unscoped (only paths: scopes)")
	}
	if body != "---\ndescription: hi\nglobs: \"*.go\"\nalwaysApply: true\n---\nBODY\n" {
		t.Fatalf("unscoped body must be untouched, got %q", body)
	}

	_, _, scoped = parsePathsFrontmatter("plain content, no frontmatter\n")
	if scoped {
		t.Fatal("no frontmatter must be unscoped")
	}
}

func TestMatchScopedPattern(t *testing.T) {
	cases := []struct {
		pattern, rel, base string
		want               bool
	}{
		{"src/**/*.go", "src/a/b.go", "b.go", true},
		{"src/**/*.go", "src/b.go", "b.go", true},
		{"src/**/*.go", "docs/b.go", "b.go", false},
		{"*.go", "any/deep/b.go", "b.go", true},
		{"*.go", "any/deep/b.txt", "b.txt", false},
		{"docs/*.md", "docs/guide.md", "guide.md", true},
		{"docs/**", "docs/a/b.md", "b.md", true},
		{"docs/", "docs/a/b.md", "b.md", true},
		{"**/*.md", "guide.md", "guide.md", true},
	}
	for _, c := range cases {
		if got := matchScopedPattern(c.pattern, c.rel, c.base); got != c.want {
			t.Errorf("matchScopedPattern(%q,%q,%q) = %v, want %v", c.pattern, c.rel, c.base, got, c.want)
		}
	}
}

func TestExpandContextReferencesImportLine(t *testing.T) {
	dir := t.TempDir()
	writeHierarchyFile(t, filepath.Join(dir, "guidelines.md"), "IMPORTED-BODY\n")
	expanded := expandContextReferences("@import guidelines.md\n", dir, gitRoot(dir))
	if !strings.Contains(expanded, "IMPORTED-BODY") {
		t.Fatalf("@import line must inline via primary expander: %q", expanded)
	}
}

func TestInstructionFormatToggleSettingRoundTrip(t *testing.T) {
	s := Settings{InstructionFormats: map[string]bool{"claude": false}}
	if FormatEnabled(s, "claude") {
		t.Fatal("claude should be disabled")
	}
	if !FormatEnabled(s, "gemini") {
		t.Fatal("absent format keys default enabled")
	}
	if !ValidInstructionFormat("Crush") || ValidInstructionFormat("nope") {
		t.Fatal("ValidInstructionFormat mismatch")
	}
	merged := MergeSettings(Settings{}, s)
	if FormatEnabled(merged, "claude") {
		t.Fatal("MergeSettings must carry instruction_formats")
	}
	safe := projectSafeSettings(s)
	if safe.InstructionFormats != nil {
		t.Fatal("project settings must not carry instruction_formats (user-scope only)")
	}
	key, ok := instructionFormatFromSettingKey("instructionformats.claude")
	if !ok || key != "claude" {
		t.Fatalf("key parse: %q %v", key, ok)
	}
}
