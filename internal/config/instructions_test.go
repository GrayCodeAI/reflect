package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeInstructionFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeGitRoot(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// isolateUserInstructions points every user-file candidate at an empty temp
// home so a developer's real ~/.reflect/ZERO.md cannot leak into a test.
// It returns the home dir so tests can plant a user file under .reflect.
func isolateUserInstructions(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
	return home
}

func TestLoadInstructionFiles_MergesAncestorsGeneralToSpecific(t *testing.T) {
	isolateUserInstructions(t)
	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), "root instructions")
	mid := filepath.Join(root, "services")
	writeInstructionFile(t, filepath.Join(mid, "AGENTS.md"), "services instructions")
	leaf := filepath.Join(mid, "api")
	writeInstructionFile(t, filepath.Join(leaf, "AGENTS.md"), "api instructions")

	files := LoadInstructionFilesFrom(leaf)
	if len(files) != 3 {
		t.Fatalf("expected 3 loaded files, got %#v", files)
	}
	wantContents := []string{"root instructions", "services instructions", "api instructions"}
	for i, want := range wantContents {
		if files[i].Content != want {
			t.Errorf("files[%d].Content = %q, want %q", i, files[i].Content, want)
		}
		if files[i].User {
			t.Errorf("files[%d] unexpectedly marked as user file", i)
		}
	}

	// The legacy merged view keeps the same general-to-specific order
	// with labeled sections.
	merged := LoadAgentsMDFrom(leaf)
	ri := strings.Index(merged, "root instructions")
	si := strings.Index(merged, "services instructions")
	ai := strings.Index(merged, "api instructions")
	if ri < 0 || si < 0 || ai < 0 || !(ri < si && si < ai) {
		t.Fatalf("expected root < services < api order in merged content:\n%s", merged)
	}
	if !strings.Contains(merged, "## Project guidelines ("+filepath.Join(root, "AGENTS.md")+")") {
		t.Fatalf("expected labeled root section in merged content:\n%s", merged)
	}
}

func TestLoadInstructionFiles_PerLevelPriority(t *testing.T) {
	isolateUserInstructions(t)
	cases := []struct {
		name  string
		files map[string]string
		want  string // path suffix that must load
	}{
		{
			name: "AGENTS.md beats ZERO.md and .zero",
			files: map[string]string{
				"AGENTS.md":         "agents content",
				"ZERO.md":           "zero content",
				".zero/AGENTS.md":   "dotzero content",
				".agents/AGENTS.md": "shared content",
			},
			want: "agents content",
		},
		{
			name: "ZERO.md beats .zero",
			files: map[string]string{
				"ZERO.md":         "zero content",
				".zero/AGENTS.md": "dotzero content",
			},
			want: "zero content",
		},
		{
			name: ".zero loads when alone at a level",
			files: map[string]string{
				".zero/AGENTS.md": "dotzero content",
			},
			want: "dotzero content",
		},
		{
			name: ".agents loads as legacy fallback when alone",
			files: map[string]string{
				".agents/AGENTS.md": "shared content",
			},
			want: "shared content",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			makeGitRoot(t, dir)
			for rel, content := range tc.files {
				writeInstructionFile(t, filepath.Join(dir, rel), content)
			}
			files := LoadInstructionFilesFrom(dir)
			if len(files) != 1 {
				t.Fatalf("expected exactly 1 file from the level, got %#v", files)
			}
			if files[0].Content != tc.want {
				t.Fatalf("loaded %q from %s, want %q", files[0].Content, files[0].Path, tc.want)
			}
		})
	}
}

func TestLoadInstructionFiles_GitRootStop(t *testing.T) {
	isolateUserInstructions(t)
	outer := t.TempDir()
	writeInstructionFile(t, filepath.Join(outer, "AGENTS.md"), "outside instructions")
	repo := filepath.Join(outer, "repo")
	makeGitRoot(t, repo)
	writeInstructionFile(t, filepath.Join(repo, "AGENTS.md"), "repo root instructions")
	sub := filepath.Join(repo, "sub")
	writeInstructionFile(t, filepath.Join(sub, "AGENTS.md"), "sub instructions")

	files := LoadInstructionFilesFrom(sub)
	var contents []string
	for _, f := range files {
		contents = append(contents, f.Content)
	}
	joined := strings.Join(contents, "|")
	if strings.Contains(joined, "outside instructions") {
		t.Fatalf("instructions above the git root must not load, got %q", joined)
	}
	if len(files) != 2 || files[0].Content != "repo root instructions" || files[1].Content != "sub instructions" {
		t.Fatalf("expected repo-root then sub files, got %#v", files)
	}
}

func TestLoadInstructionFiles_NestedGitRootStop(t *testing.T) {
	isolateUserInstructions(t)
	outer := t.TempDir()
	makeGitRoot(t, outer)
	writeInstructionFile(t, filepath.Join(outer, "AGENTS.md"), "outer repo instructions")
	inner := filepath.Join(outer, "inner")
	// A .git file (worktree/submodule style) also marks a repo root.
	writeInstructionFile(t, filepath.Join(inner, ".git"), "gitdir: elsewhere")
	writeInstructionFile(t, filepath.Join(inner, "AGENTS.md"), "inner repo instructions")
	leaf := filepath.Join(inner, "pkg")
	writeInstructionFile(t, filepath.Join(leaf, "AGENTS.md"), "leaf instructions")

	files := LoadInstructionFilesFrom(leaf)
	if len(files) != 2 || files[0].Content != "inner repo instructions" || files[1].Content != "leaf instructions" {
		t.Fatalf("expected only inner-repo files, got %#v", files)
	}
}

func TestLoadInstructionFiles_PerFileCap(t *testing.T) {
	isolateUserInstructions(t)
	dir := t.TempDir()
	makeGitRoot(t, dir)
	writeInstructionFile(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("a", 9000))

	files := LoadInstructionFilesFrom(dir)
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %#v", files)
	}
	if files[0].Bytes != 9000 {
		t.Errorf("Bytes = %d, want 9000", files[0].Bytes)
	}
	if !files[0].Truncated {
		t.Error("expected Truncated for an over-cap file")
	}
	if len(files[0].Content) != maxInstructionFileSize {
		t.Errorf("content length = %d, want per-file cap %d", len(files[0].Content), maxInstructionFileSize)
	}
	// Legacy single-file view keeps a truncation warning.
	merged := LoadAgentsMDFrom(dir)
	if !strings.Contains(merged, "[WARNING: instruction file truncated") {
		t.Fatalf("expected truncation warning in legacy merged content, got tail %q", merged[max(0, len(merged)-120):])
	}
}

func TestApplyInstructionTotalCap_DropsLowestPrecedenceFirst(t *testing.T) {
	isolateUserInstructions(t)
	userPath := filepath.Join(t.TempDir(), "ZERO.md")
	writeInstructionFile(t, userPath, strings.Repeat("u", maxInstructionFileSize))

	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("r", maxInstructionFileSize))
	a := filepath.Join(root, "a")
	writeInstructionFile(t, filepath.Join(a, "AGENTS.md"), strings.Repeat("m", maxInstructionFileSize))
	b := filepath.Join(a, "b")
	writeInstructionFile(t, filepath.Join(b, "AGENTS.md"), strings.Repeat("b", maxInstructionFileSize))
	c := filepath.Join(b, "c")
	writeInstructionFile(t, filepath.Join(c, "AGENTS.md"), strings.Repeat("c", maxInstructionFileSize))

	// 5 files x 8KiB = 40KiB; the 8KiB excess drops the lowest-precedence
	// (user) file entirely and leaves every project file intact.
	files := loadInstructionFiles(c, instructionLoadOptions{userPath: userPath})
	if len(files) != 5 {
		t.Fatalf("expected 5 files, got %d: %#v", len(files), files)
	}
	if !files[0].User || !files[0].Dropped || files[0].Content != "" {
		t.Fatalf("expected user file dropped first, got %#v", files[0])
	}
	total := 0
	for _, f := range files[1:] {
		if f.Dropped || f.Truncated {
			t.Errorf("project file %s unexpectedly truncated/dropped: %#v", f.Path, f)
		}
		total += len(f.Content)
	}
	if total != maxInstructionTotalSize {
		t.Errorf("project content total = %d, want %d", total, maxInstructionTotalSize)
	}
	formatted := FormatInstructions(files)
	if !strings.Contains(formatted, "instruction files dropped due to the 32KiB total instruction cap") {
		t.Fatalf("expected dropped-files warning:\n%.200s", formatted)
	}
	if strings.Contains(formatted, "## User guidelines") {
		t.Fatal("dropped user file must not render a User guidelines section")
	}
}

func TestApplyInstructionTotalCap_PartiallyTruncatesLowest(t *testing.T) {
	isolateUserInstructions(t)
	userPath := filepath.Join(t.TempDir(), "ZERO.md")
	writeInstructionFile(t, userPath, strings.Repeat("u", maxInstructionFileSize))

	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("r", maxInstructionFileSize))
	a := filepath.Join(root, "a")
	writeInstructionFile(t, filepath.Join(a, "AGENTS.md"), strings.Repeat("m", maxInstructionFileSize))
	b := filepath.Join(a, "b")
	writeInstructionFile(t, filepath.Join(b, "AGENTS.md"), strings.Repeat("b", maxInstructionFileSize))
	c := filepath.Join(b, "c")
	// Final level is small enough that the excess (500 bytes) only trims
	// the lowest-precedence user file instead of dropping it.
	writeInstructionFile(t, filepath.Join(c, "AGENTS.md"), strings.Repeat("c", 500))

	// Total: 8192*4 + 500 = 33268; excess over 32KiB is 500.
	files := loadInstructionFiles(c, instructionLoadOptions{userPath: userPath})
	if len(files) != 5 {
		t.Fatalf("expected 5 files, got %d", len(files))
	}
	user := files[0]
	if user.Dropped || !user.Truncated {
		t.Fatalf("expected user file partially truncated, got %#v", user)
	}
	if len(user.Content) != maxInstructionFileSize-500 {
		t.Fatalf("user content length = %d, want %d", len(user.Content), maxInstructionFileSize-500)
	}
	total := 0
	for _, f := range files {
		total += len(f.Content)
	}
	if total != maxInstructionTotalSize {
		t.Errorf("total included content = %d, want cap %d", total, maxInstructionTotalSize)
	}
}

func TestLoadInstructionFiles_UserLowestPrecedence(t *testing.T) {
	home := isolateUserInstructions(t)
	writeInstructionFile(t, filepath.Join(home, ".reflect", "ZERO.md"), "user instructions")

	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), "project instructions")

	files := LoadInstructionFilesFrom(root)
	if len(files) != 2 {
		t.Fatalf("expected user + project files, got %#v", files)
	}
	if !files[0].User || files[0].Content != "user instructions" {
		t.Fatalf("expected user ZERO.md first (lowest precedence), got %#v", files[0])
	}
	if files[1].User || files[1].Content != "project instructions" {
		t.Fatalf("expected project file second, got %#v", files[1])
	}

	formatted := FormatInstructions(files)
	ui := strings.Index(formatted, "## User guidelines")
	pi := strings.Index(formatted, "## Project guidelines")
	if ui < 0 || pi < 0 || ui > pi {
		t.Fatalf("expected ## User guidelines before ## Project guidelines:\n%s", formatted)
	}
	if !strings.Contains(formatted, "Personal preference") {
		t.Fatalf("expected personal-preference labeling:\n%s", formatted)
	}
}

func TestLoadInstructionFiles_CaseInsensitiveBasename(t *testing.T) {
	home := isolateUserInstructions(t)
	// Lower/mixed-case user file.
	writeInstructionFile(t, filepath.Join(home, ".reflect", "zero.md"), "lowercase user instructions")

	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "agents.md"), "lowercase project instructions")
	sub := filepath.Join(root, "sub")
	writeInstructionFile(t, filepath.Join(sub, "Zero.md"), "mixed-case zero instructions")

	files := LoadInstructionFilesFrom(sub)
	if len(files) != 3 {
		t.Fatalf("expected user + 2 project files, got %#v", files)
	}
	if filepath.Base(files[0].Path) != "zero.md" || !files[0].User {
		t.Errorf("expected lowercase user zero.md first, got %#v", files[0])
	}
	if filepath.Base(files[1].Path) != "agents.md" {
		t.Errorf("expected lowercase agents.md, got %s", files[1].Path)
	}
	if filepath.Base(files[2].Path) != "Zero.md" {
		t.Errorf("expected mixed-case Zero.md, got %s", files[2].Path)
	}
}

func TestLoadInstructionFiles_SingleFileLegacyBareContent(t *testing.T) {
	isolateUserInstructions(t)
	dir := t.TempDir()
	makeGitRoot(t, dir)
	writeInstructionFile(t, filepath.Join(dir, "AGENTS.md"), "only instructions")

	if got := LoadAgentsMDFrom(dir); got != "only instructions" {
		t.Fatalf("single-file legacy return = %q, want bare content", got)
	}
	// But the labeled formatter used for the system prompt still labels it.
	formatted := FormatInstructions(LoadInstructionFilesFrom(dir))
	if !strings.Contains(formatted, "## Project guidelines ("+filepath.Join(dir, "AGENTS.md")+")") {
		t.Fatalf("expected labeled section in formatted instructions:\n%s", formatted)
	}
}

func TestLoadInstructionFiles_ExpandsRefsPerLevel(t *testing.T) {
	isolateUserInstructions(t)
	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "shared.md"), "shared root guidance")
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), "# root\n@shared.md\n")
	leaf := filepath.Join(root, "leaf")
	writeInstructionFile(t, filepath.Join(leaf, "AGENTS.md"), "leaf instructions")

	merged := LoadAgentsMDFrom(leaf)
	if !strings.Contains(merged, "shared root guidance") {
		t.Fatalf("expected @shared.md expanded relative to the root file:\n%s", merged)
	}
	if !strings.Contains(merged, "leaf instructions") {
		t.Fatalf("expected leaf instructions:\n%s", merged)
	}
}

func TestLoadInstructionFiles_UserFileNotDuplicatedOnProjectWalk(t *testing.T) {
	home := isolateUserInstructions(t)
	// The user config dir is itself inside the walked project tree: its
	// ZERO.md must load once (as the user file), not again as a project file.
	writeInstructionFile(t, filepath.Join(home, ".reflect", "ZERO.md"), "shared instructions")
	proj := filepath.Join(home, ".reflect", "proj")
	makeGitRoot(t, filepath.Join(home, ".reflect"))
	writeInstructionFile(t, filepath.Join(proj, "AGENTS.md"), "project instructions")

	files := LoadInstructionFilesFrom(proj)
	if len(files) != 2 {
		t.Fatalf("expected user + project files without duplication, got %#v", files)
	}
	if !files[0].User || files[0].Content != "shared instructions" {
		t.Fatalf("expected single user entry first, got %#v", files[0])
	}
	if files[1].Content != "project instructions" {
		t.Fatalf("expected project file second, got %#v", files[1])
	}
}

func TestFormatInstructionInspector(t *testing.T) {
	root := t.TempDir()
	projectPath := filepath.Join(root, "AGENTS.md")
	userPath := filepath.Join(root, "ZERO.md")
	files := []LoadedInstruction{
		{Path: userPath, Bytes: 9000, Content: strings.Repeat("u", 10), Truncated: true, User: true},
		{Path: projectPath, Bytes: 42, Content: "project instructions"},
		{Path: filepath.Join(root, "sub", "AGENTS.md"), Bytes: 8192, Dropped: true, Truncated: true},
	}
	got := FormatInstructionInspector(files)
	want := fmt.Sprintf("Loaded instruction files (3):\n- %s (9000 bytes) [user, truncated (included 10 bytes)]\n- %s (42 bytes)\n- %s (8192 bytes) [dropped: 32KiB total cap (included 0 bytes)]",
		userPath, projectPath, filepath.Join(root, "sub", "AGENTS.md"))
	if got != want {
		t.Fatalf("inspector output mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if empty := FormatInstructionInspector(nil); empty != "No instruction files loaded." {
		t.Fatalf("empty inspector = %q", empty)
	}
}

func TestBuildDeferredContext_IncludesUserOnceAndLabels(t *testing.T) {
	home := isolateUserInstructions(t)
	writeInstructionFile(t, filepath.Join(home, ".reflect", "ZERO.md"), "user instructions")

	root := t.TempDir()
	makeGitRoot(t, root)
	writeInstructionFile(t, filepath.Join(root, "AGENTS.md"), "root instructions")
	sub := filepath.Join(root, "sub")
	writeInstructionFile(t, filepath.Join(sub, "AGENTS.md"), "sub instructions")
	extra := t.TempDir()
	makeGitRoot(t, extra)
	writeInstructionFile(t, filepath.Join(extra, "AGENTS.md"), "extra instructions")

	orig, _ := os.Getwd()
	_ = os.Chdir(sub)
	defer os.Chdir(orig)

	ctx := BuildDeferredContextWithDirs([]string{extra})
	if strings.Count(ctx, "## User guidelines") != 1 {
		t.Fatalf("expected exactly one User guidelines section (not duplicated for extra dirs):\n%s", ctx)
	}
	if !strings.Contains(ctx, "## Project guidelines ("+filepath.Join(root, "AGENTS.md")+")") ||
		!strings.Contains(ctx, "## Project guidelines ("+filepath.Join(sub, "AGENTS.md")+")") {
		t.Fatalf("expected labeled root and sub project sections:\n%s", ctx)
	}
	if !strings.Contains(ctx, "extra instructions") {
		t.Fatalf("expected extra directory instructions:\n%s", ctx)
	}
	ui := strings.Index(ctx, "user instructions")
	ri := strings.Index(ctx, "root instructions")
	if ui < 0 || ri < 0 || ui > ri {
		t.Fatalf("expected user instructions before project instructions:\n%s", ctx)
	}
}
