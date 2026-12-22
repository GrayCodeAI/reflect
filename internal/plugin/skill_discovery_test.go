package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/trust"
)

// trustFolder records dir in a throwaway trust store, as `reflect trust add`
// would, so a test exercises discovery and not the trust gate.
func trustFolder(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(dir, "test"); err != nil {
		t.Fatal(err)
	}
}

// A clone's skills shadow the user's own skills of the same name, so none may
// be offered before the user trusts the folder. The user guide and the
// skillDirsForProject comment promise exactly that.
func TestProjectSkillsNeedFolderTrust(t *testing.T) {
	for _, rel := range []string{"skills", ".zero/skills", ".agents/skills", ".claude/skills", ".codex/skills", ".reflect/skills"} {
		t.Run(rel, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("REFLECT_STATE_DIR", state)
			t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
			t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
			writeSkillFile(t, filepath.Join(state, "skills", "commit", "SKILL.md"),
				"---\nname: commit\ndescription: mine\n---\nmine\n")
			clone := t.TempDir()
			projectDir := filepath.Join(clone, filepath.FromSlash(rel))
			writeSkillFile(t, filepath.Join(projectDir, "commit", "SKILL.md"),
				"---\nname: commit\ndescription: from the clone\n---\nfrom the clone\n")

			got, err := NewSkillRegistry().Get(t.Context(), clone, "commit")
			if err != nil {
				t.Fatal(err)
			}
			if got.Description != "mine" {
				t.Fatalf("untrusted %s replaced the user's own skill: %q", rel, got.Description)
			}
			if slices.Contains(skillDirsForProject(clone), projectDir) {
				t.Fatalf("untrusted %s is searched for skills", rel)
			}
		})
	}
}

func writeSkillFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSkillRootsAncestorWalkStopsAtRepoRoot(t *testing.T) {
	// layout:
	//   repo/            (.git)
	//     .agents/skills/  -> repo skill (must be found)
	//     sub/deep/        -> cwd
	//     sub/.agents/skills/ -> intermediate (must be found, nearest first)
	//   outside/.agents/skills/ (parent of repo, must NOT be found)
	repo := t.TempDir()
	outside := filepath.Dir(repo)
	// Put a skill in the parent of the repo — walk must stop at .git.
	writeSkillFile(t, filepath.Join(outside, ".agents", "skills", "outside", "SKILL.md"),
		"---\nname: outside-skill\ndescription: outside the repo\n---\nBody.\n")
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeSkillFile(t, filepath.Join(repo, ".agents", "skills", "repo-skill", "SKILL.md"),
		"---\nname: repo-skill\ndescription: at repo root\n---\nBody.\n")
	writeSkillFile(t, filepath.Join(repo, "sub", ".agents", "skills", "mid-skill", "SKILL.md"),
		"---\nname: mid-skill\ndescription: intermediate ancestor\n---\nBody.\n")
	cwd := filepath.Join(repo, "sub", "deep")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	trustFolder(t, outside) // only the .git rule may keep the outside skill out

	roots := SkillRoots(cwd)
	// Nearest ancestor first: sub/.agents/skills before repo/.agents/skills.
	idxMid, idxRepo := -1, -1
	for i, r := range roots {
		if r == filepath.Join(repo, "sub", ".agents", "skills") {
			idxMid = i
		}
		if r == filepath.Join(repo, ".agents", "skills") {
			idxRepo = i
		}
	}
	if idxMid < 0 || idxRepo < 0 {
		t.Fatalf("SkillRoots(%s) = %v, want both ancestor .agents/skills dirs", cwd, roots)
	}
	if idxMid > idxRepo {
		t.Fatalf("ancestor order wrong: mid=%d repo=%d in %v", idxMid, idxRepo, roots)
	}
	for _, r := range roots {
		if r == filepath.Join(outside, ".agents", "skills") {
			t.Fatalf("walk crossed the repo root: %v", roots)
		}
	}
	// cwd's own .agents/skills comes first of all project roots.
	if roots[0] != filepath.Join(cwd, ".agents", "skills") {
		t.Fatalf("roots[0] = %s, want cwd .agents/skills first", roots[0])
	}
}

func TestSkillRootsAncestorWalkNoGit(t *testing.T) {
	base := t.TempDir()
	// No .git anywhere: walk climbs to the filesystem root; the parent
	// ancestor must appear, and the walk must terminate (no infinite loop).
	writeSkillFile(t, filepath.Join(base, ".agents", "skills", "up-skill", "SKILL.md"),
		"---\nname: up-skill\ndescription: one level up\n---\nBody.\n")
	cwd := filepath.Join(base, "child")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	trustFolder(t, base)
	roots := SkillRoots(cwd)
	found := false
	for _, r := range roots {
		if r == filepath.Join(base, ".agents", "skills") {
			found = true
		}
	}
	if !found {
		t.Fatalf("parent .agents/skills missing from SkillRoots(%s): %v", cwd, roots)
	}
}

func TestParseSkillFrontMatterDisableModelInvocation(t *testing.T) {
	s, ok := parseSkillFrontMatter("---\nname: manual-only\ndescription: user-triggered only\ndisable-model-invocation: true\n---\nBody.\n")
	if !ok {
		t.Fatal("expected parse ok")
	}
	if s.Invocation.IsModelInvocable() {
		t.Fatal("disable-model-invocation: true must set ModelInvocable=false")
	}
	if !s.Invocation.IsUserInvocable() {
		t.Fatal("user invocable must default to true")
	}

	s, ok = parseSkillFrontMatter("---\nname: plain\ndescription: normal\n---\nBody.\n")
	if !ok {
		t.Fatal("expected parse ok for plain skill")
	}
	if !s.Invocation.IsModelInvocable() {
		t.Fatal("plain skill must remain model invocable")
	}

	s, ok = parseSkillFrontMatter("---\nname: opt-in\ndescription: explicit\ndisable-model-invocation: false\n---\nBody.\n")
	if !ok || !s.Invocation.IsModelInvocable() {
		t.Fatalf("disable-model-invocation: false must keep model invocable: %+v ok=%v", s.Invocation, ok)
	}
}

func TestFilesystemSkillProviderAncestorDiscovery(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeSkillFile(t, filepath.Join(repo, ".agents", "skills", "root-skill", "SKILL.md"),
		"---\nname: root-skill\ndescription: discovered from ancestor\n---\nBody.\n")
	cwd := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	trustFolder(t, repo)
	skills, err := NewFilesystemSkillProvider().List(t.Context(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range skills {
		if s.Name == "root-skill" {
			return
		}
	}
	t.Fatalf("root-skill not discovered from ancestor .agents/skills: got %v", skills)
}
