package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseShortstat(t *testing.T) {
	cases := []struct {
		in              string
		files, ins, del int
		ok              bool
	}{
		{"2 files changed, 10 insertions(+), 3 deletions(-)", 2, 10, 3, true},
		{"1 file changed, 5 insertions(+)", 1, 5, 0, true},
		{"1 file changed, 1 deletion(-)", 1, 0, 1, true},
		{"3 files changed, 0 insertions(+), 0 deletions(-)", 3, 0, 0, true},
		{"", 0, 0, 0, false},
		{"garbage", 0, 0, 0, false},
	}
	for _, tc := range cases {
		f, i, d, ok := ParseShortstat(tc.in)
		if f != tc.files || i != tc.ins || d != tc.del || ok != tc.ok {
			t.Errorf("ParseShortstat(%q) = %d,%d,%d,%v want %d,%d,%d,%v", tc.in, f, i, d, ok, tc.files, tc.ins, tc.del, tc.ok)
		}
	}
}

// Golden test: the exact deterministic rendering of a structured compare
// report (evidence, recommendation, human-required footer).
func TestFormatCompareReportGolden(t *testing.T) {
	report := CompareReport{
		Base: "main",
		Candidates: []CandidateReport{
			{
				Candidate:   Candidate{Attempt: 1, Branch: "reflect-exec/1", Worktree: "/wt1", OK: true, TokensIn: 100, TokensOut: 50, Turns: 3, Duration: "1s", Setup: SetupRan},
				Diffstat:    "2 files changed, 10 insertions(+), 3 deletions(-)",
				HasDiffstat: true, DiffFiles: 2, Insertions: 10, Deletions: 3,
				Verify: VerifyPass, VerifyDetail: "exit 0",
				ApplyMethod: ApplyCherryPick,
				ApplyDetail: "cherry-pick 1 commit(s) from reflect-exec/1 onto HEAD (clean merge-tree check)",
			},
			{
				Candidate:   Candidate{Attempt: 2, Branch: "reflect-exec/2", Worktree: "/wt2", OK: false, Error: "boom", TokensIn: 10, TokensOut: 10, Turns: 1, Duration: "2s"},
				Diffstat:    "1 file changed, 5 insertions(+)",
				HasDiffstat: true, DiffFiles: 1, Insertions: 5,
				Verify: VerifyNotRun,
			},
		},
	}
	Recommend(&report)
	if !report.HumanRequired {
		t.Fatal("recommendation must always require a human")
	}
	got := FormatCompareReport(report)
	want := `=== fan-out comparison (base: main, worktrees kept for inspection) ===

#1 ok [recommended]
  branch:    reflect-exec/1
  worktree:  /wt1
  diffstat:  2 files changed, 10 insertions(+), 3 deletions(-)
  verify:    pass (exit 0)
  tokens:    in=100 out=50 turns=3
  duration:  1s
  apply:     cherry-pick (cherry-pick 1 commit(s) from reflect-exec/1 onto HEAD (clean merge-tree check))
  evidence:  run ok
  evidence:  diffstat: 2 files changed, 10 insertions(+), 3 deletions(-)
  evidence:  verify: pass
  evidence:  worktree setup hook: ran
  evidence:  apply: cherry-pick 1 commit(s) from reflect-exec/1 onto HEAD (clean merge-tree check)
  evidence:  tokens: in=100 out=50 total=150 turns=3
  evidence:  lowest total tokens among eligible candidates

#2 failed — boom
  branch:    reflect-exec/2
  worktree:  /wt2
  diffstat:  1 file changed, 5 insertions(+)
  verify:    not run
  tokens:    in=10 out=10 turns=1
  duration:  2s
  evidence:  run failed: boom
  evidence:  diffstat: 1 file changed, 5 insertions(+)
  evidence:  verify: not run
  evidence:  tokens: in=10 out=10 total=20 turns=1

Recommendation: #1
  - candidate #1 recommended: score 58 (verify=pass, diff=2 file(s), total tokens=150)
  - heuristic only — a human must pick the winner (HumanRequired)
Human required: Reflect never auto-merges. Pick a winner, then apply it with --fanout-apply-branch <branch> (fast-forward/cherry-pick only; conflicts block) or the printed git commands.
`
	if got != want {
		t.Fatalf("golden mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRecommendNeverPicksConflictingOrFailed(t *testing.T) {
	report := CompareReport{Base: "main", Candidates: []CandidateReport{
		{Candidate: Candidate{Attempt: 1, Branch: "b1", OK: true, TokensIn: 5}, Verify: VerifyPass, Conflicts: []string{"x.go"}, ApplyMethod: ApplyBlocked},
		{Candidate: Candidate{Attempt: 2, Branch: "b2", OK: false, Error: "nope"}, Verify: VerifyPass},
		{Candidate: Candidate{Attempt: 3, Branch: "b3", OK: true, TokensIn: 500}, Verify: VerifyNotRun, ApplyMethod: ApplyCherryPick},
	}}
	Recommend(&report)
	if report.RecommendedAttempt != 3 {
		t.Fatalf("recommended #%d, want #3 (only eligible)", report.RecommendedAttempt)
	}
	if !report.HumanRequired {
		t.Fatal("HumanRequired must be true")
	}

	none := CompareReport{Base: "main", Candidates: []CandidateReport{
		{Candidate: Candidate{Attempt: 1, Branch: "b1", OK: false, Error: "x"}, Verify: VerifyNotRun},
	}}
	Recommend(&none)
	if none.RecommendedAttempt != 0 {
		t.Fatalf("no eligible candidate must recommend none, got #%d", none.RecommendedAttempt)
	}
}

// --- git-backed apply tests -------------------------------------------------

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed git binary, test-internal args
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	gitOut(t, dir, "init", "-b", "main")
	gitOut(t, dir, "config", "user.email", "test@example.com")
	gitOut(t, dir, "config", "user.name", "Test")
	writeFile(t, filepath.Join(dir, "file.txt"), "base\n")
	gitOut(t, dir, "add", ".")
	gitOut(t, dir, "commit", "-m", "base")
	return dir
}

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	gitOut(t, dir, "add", "-A")
	gitOut(t, dir, "commit", "-m", msg)
}

// No-auto-merge: a conflicting candidate blocks the plan, ApplyCandidate
// returns ErrHumanRequired, and HEAD/worktree are untouched.
func TestNoAutoMergeConflictingCandidate(t *testing.T) {
	dir := initGitRepo(t)
	gitOut(t, dir, "checkout", "-b", "cand-conflict")
	writeFile(t, filepath.Join(dir, "file.txt"), "candidate\n")
	commitAll(t, dir, "candidate change")
	gitOut(t, dir, "checkout", "main")
	writeFile(t, filepath.Join(dir, "file.txt"), "main-change\n")
	commitAll(t, dir, "main change")

	headBefore := gitOut(t, dir, "rev-parse", "HEAD")
	plan, err := PlanApply(context.Background(), dir, "cand-conflict")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Method != ApplyBlocked {
		t.Fatalf("plan method = %s (%s), want blocked", plan.Method, plan.Reason)
	}
	found := false
	for _, c := range plan.Conflicts {
		if c == "file.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("conflicts %v should name file.txt (reason: %s)", plan.Conflicts, plan.Reason)
	}
	if _, err := ApplyCandidate(context.Background(), dir, "cand-conflict"); !errors.Is(err, ErrHumanRequired) {
		t.Fatalf("apply conflicting: want ErrHumanRequired, got %v", err)
	}
	if got := gitOut(t, dir, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("HEAD mutated by blocked apply: %s -> %s", headBefore, got)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "file.txt")); string(data) != "main-change\n" {
		t.Fatalf("worktree mutated: %q", data)
	}
}

func TestApplyCherryPickCreatesNoMergeCommit(t *testing.T) {
	dir := initGitRepo(t)
	gitOut(t, dir, "checkout", "-b", "cand-add")
	writeFile(t, filepath.Join(dir, "b.txt"), "from candidate\n")
	commitAll(t, dir, "add b")
	gitOut(t, dir, "checkout", "main")
	writeFile(t, filepath.Join(dir, "c.txt"), "from main\n")
	commitAll(t, dir, "add c")

	plan, err := ApplyCandidate(context.Background(), dir, "cand-add")
	if err != nil {
		t.Fatalf("apply: %v (plan %+v)", err, plan)
	}
	if plan.Method != ApplyCherryPick {
		t.Fatalf("method=%s reason=%s", plan.Method, plan.Reason)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(data) != "from candidate\n" {
		t.Fatalf("b.txt not applied: %q", data)
	}
	parents := strings.Fields(gitOut(t, dir, "rev-list", "--parents", "-n", "1", "HEAD"))
	if len(parents) != 2 {
		t.Fatalf("HEAD has %d parents — a merge commit was created!", len(parents)-1)
	}
}

func TestApplyFastForward(t *testing.T) {
	dir := initGitRepo(t)
	gitOut(t, dir, "checkout", "-b", "cand-ff")
	writeFile(t, filepath.Join(dir, "b.txt"), "ff\n")
	commitAll(t, dir, "add b")
	gitOut(t, dir, "checkout", "main")

	plan, err := ApplyCandidate(context.Background(), dir, "cand-ff")
	if err != nil {
		t.Fatalf("apply ff: %v (plan %+v)", err, plan)
	}
	if plan.Method != ApplyFastForward {
		t.Fatalf("method=%s reason=%s", plan.Method, plan.Reason)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatalf("b.txt missing after ff: %v", err)
	}
}

func TestCollectCandidateDiffstatFromWorktree(t *testing.T) {
	dir := initGitRepo(t)
	writeFile(t, filepath.Join(dir, "file.txt"), "base\nchanged uncommitted\n")
	cr := CollectCandidate(context.Background(), dir, "main", Candidate{Attempt: 1, Branch: "main", Worktree: dir, OK: true})
	if !cr.HasDiffstat || cr.DiffFiles != 1 {
		t.Fatalf("collect diffstat: %+v", cr)
	}
}
