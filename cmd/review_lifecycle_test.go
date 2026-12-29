package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func reviewTestStore(t *testing.T, dir string) *ReviewStore {
	t.Helper()
	store, err := OpenReviewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestReviewConcernsRejectUnknownChecksBeforeStarting(t *testing.T) {
	for _, flags := range []string{"typographical", "bugs,styl", " , ", "style,"} {
		if picked, err := selectReviewConcerns(flags); err == nil || len(picked) != 0 {
			t.Errorf("unexpected selection for %q: %v / %v", flags, picked, err)
		}
	}
	picked, err := selectReviewConcerns("Style, bugs, style")
	if err != nil || len(picked) != 2 || picked[0].Name != "bugs" || picked[1].Name != "style" {
		t.Fatalf("expected just the requested checks, once each: %v / %v", picked, err)
	}
	if all, err := selectReviewConcerns(""); err != nil || len(all) != len(DefaultConcerns()) {
		t.Errorf("default selection: %v / %v", all, err)
	}
}

func TestResolveReviewUsesUniqueCommitPrefixAndLatestAttempt(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	sha := "abcd1234" + strings.Repeat("0", 32)
	first, err := s.Start(sha)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(first, ReviewStatusFailed); err != nil {
		t.Fatal(err)
	}
	second, err := s.Start(sha)
	if err != nil || second == 0 {
		t.Fatalf("retry: %v / %d", err, second)
	}
	for _, ref := range []string{sha, "ABCD1234", "abcd", strconv.FormatInt(second, 10)} {
		r, err := resolveReview(s, ref)
		if err != nil || r.ID != second || r.shortSHA() != "abcd1234" {
			t.Fatalf("resolve %q: %v / %v", ref, r, err)
		}
	}
	if _, err := s.Start("abcd1234" + strings.Repeat("1", 32)); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"abcd1234", "abc", "abcd%", "*", "0000"} {
		if _, err := resolveReview(s, ref); err == nil {
			t.Errorf("ambiguous or nonexistent ref %q resolved", ref)
		}
	}
	if got := (&ReviewRecord{SHA: "abcd"}).shortSHA(); got != "abcd" {
		t.Errorf("short legacy SHA: %q", got)
	}
	if _, err := s.db.Exec("UPDATE reviews SET findings_json='{' WHERE id=?", second); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{sha, "abcd12340", strconv.FormatInt(second, 10)} {
		if _, err := resolveReview(s, ref); err == nil || !strings.Contains(err.Error(), "decode findings") {
			t.Fatalf("missing read error for %q: %v", ref, err)
		}
	}
}

func TestReviewFixTargetsOnlyCompleteOpenReviewsOnce(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	insert := func(sha string, status ReviewStatus) int64 {
		t.Helper()
		id, err := s.Start(sha)
		if err != nil {
			t.Fatal(err)
		}
		if status != ReviewStatusRunning {
			result := &reviewcontracts.Result{Findings: []reviewcontracts.Finding{{File: "a.go", Message: "check name"}}}
			if err := s.Update(id, status, result); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	open := insert("abcdef12", ReviewStatusOpen)
	insert("deadbeef", ReviewStatusFailed)
	insert("edabcd12", ReviewStatusRunning)
	for _, refs := range [][]string{nil, {"abcdef12", strconv.FormatInt(open, 10)}} {
		selected, err := s.fixTargets(refs)
		if err != nil || len(selected) != 1 || selected[0].ID != open {
			t.Fatalf("targets for %v: %v / %v", refs, selected, err)
		}
	}
	for _, ref := range []string{"deadbeef", "edabcd12"} {
		if targets, err := s.fixTargets([]string{"abcdef12", ref}); err == nil || len(targets) != 0 {
			t.Fatalf("allowed partial or incomplete work on %q", ref)
		}
	}
	if err := s.SetStatus(open, ReviewStatusClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.fixTargets([]string{"abcdef12"}); err == nil {
		t.Fatal("allowed a closed review to trigger fixes")
	}
}

func TestReviewStartExclusiveAcrossStoresAndRetry(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	a, b := reviewTestStore(t, dir), reviewTestStore(t, dir)
	start := make(chan struct{})
	type result struct {
		id  int64
		err error
	}
	results := make(chan result, 2)
	for _, s := range []*ReviewStore{a, b} {
		go func() {
			<-start
			id, err := s.Start("abc123")
			results <- result{id, err}
		}()
	}
	close(start)
	x, y := <-results, <-results
	if x.err != nil || y.err != nil || (x.id == 0) == (y.id == 0) {
		t.Fatalf("expected one winner, got %+v and %+v", x, y)
	}
	id := x.id + y.id
	if err := a.SetStatus(id, ReviewStatusFailed); err != nil {
		t.Fatal(err)
	}
	next, err := b.Start("abc123")
	if err != nil || next <= id {
		t.Fatalf("failed retry: %d %v", next, err)
	}
	if err := a.SetStatus(next, ReviewStatusPassed); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Start("abc123"); err != nil || got != 0 {
		t.Fatalf("repeated a completed review: %d %v", got, err)
	}
}

func TestEvaluateReviewPersistsOnlyCompletedPasses(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	for _, tt := range []struct {
		name, answer string
		fail         bool
		want         ReviewStatus
		findings     int
	}{
		{"clean", "[]", false, ReviewStatusPassed, 0},
		{"fenced", "```json\n[]\n```", false, ReviewStatusPassed, 0},
		{"timeout", "[]", true, ReviewStatusFailed, 0},
		{"empty", "", false, ReviewStatusFailed, 0},
		{"invalid", "[{}]", false, ReviewStatusFailed, 0},
		{"open", `[{"file":"a.go","line":1,"message":"format this","severity":"low"}]`, false, ReviewStatusOpen, 1},
		{"partial", `[{"file":"a.go","line":1,"message":"format this","severity":"low"}]`, true, ReviewStatusFailed, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, err := s.Start(tt.name)
			if err != nil {
				t.Fatal(err)
			}
			checks := []ReviewConcern{{Name: "style", Prompt: "style"}, {Name: "bugs", Prompt: "logic"}}
			status, result, err := evaluateReview(t.Context(), "diff", checks, func(_ context.Context, prompt string) (string, error) {
				if strings.HasPrefix(prompt, "logic") {
					if tt.fail {
						return "", context.DeadlineExceeded
					}
					return "[]", nil
				}
				return tt.answer, nil
			})
			if status != tt.want || (err != nil) != (tt.want == ReviewStatusFailed) {
				t.Fatalf("outcome=%s err=%v", status, err)
			}
			if tt.fail && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("lost deadline error")
			}
			if err := s.Update(id, status, result); err != nil {
				t.Fatal(err)
			}
			saved, err := s.GetBySHA(tt.name)
			if err != nil || saved.Status != tt.want || len(saved.Findings) != tt.findings {
				t.Fatalf("saved=%#v err=%v", saved, err)
			}
			if tt.want == ReviewStatusFailed && (!strings.Contains(saved.outcomeNote(), "incomplete") || strings.Contains(saved.Report, "No issues found")) {
				t.Errorf("failed review shown as complete: %q", saved.Report)
			}
		})
	}
}

func TestReviewStoreRetainsClosedReview(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	id, err := s.Create("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(id, ReviewStatusRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(id, ReviewStatusClosed); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(id, ReviewStatusPassed, &reviewcontracts.Result{Report: "too late"}); err == nil {
		t.Error("stale result succeeded")
	}
	if err := s.SetStatus(id, ReviewStatusFailed); err == nil {
		t.Error("stale failure succeeded")
	}
	if err := s.SetStatus(id+100, ReviewStatusRunning); err == nil {
		t.Error("missing row reported success")
	}
	r, err := s.Get(id)
	if err != nil || r.Status != ReviewStatusClosed || r.Report != "" {
		t.Fatalf("closed review changed: %#v, %v", r, err)
	}
}

func TestReviewStoreLatestAttemptWinsTimestampTie(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	first, err := s.Create("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(first, ReviewStatusFailed); err != nil {
		t.Fatal(err)
	}
	last, err := s.Create("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), "UPDATE reviews SET created_at = '2025-01-01 00:00:00'"); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetBySHA("abc123")
	if err != nil || r.ID != last {
		t.Fatalf("got %#v, %v, want latest id %d", r, err, last)
	}
}

func TestReviewCommitDiffRootEmptyAndMerge(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	t.Chdir(t.TempDir())
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "Review Test")
	git("config", "user.email", "test@example.invalid")
	git("config", "commit.gpgsign", "false")
	write := func(file string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", file)
		git("commit", "-m", file)
	}
	diff := func() string {
		t.Helper()
		sha, err := resolveReviewCommit(t.Context(), "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		out, err := getCommitDiff(t.Context(), sha)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write("first")
	if !strings.Contains(diff(), "+first") {
		t.Fatal("root commit disappeared")
	}
	git("commit", "--allow-empty", "-m", "empty")
	if got := diff(); got != "" {
		t.Fatalf("nonempty output %q", got)
	}
	git("switch", "-c", "topic")
	write("topic-change")
	git("switch", "main")
	write("other-change")
	git("merge", "--no-edit", "topic")
	if got := diff(); !strings.Contains(got, "+topic-change") || strings.Contains(got, "+other-change") {
		t.Fatalf("bad merge diff %q", got)
	}
	if _, err := resolveReviewCommit(t.Context(), "bad"); err == nil {
		t.Fatal("unknown commit accepted")
	}
}

func TestReviewResultWriteFailureCanRetry(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	id, err := s.Start("first")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.ExecContext(t.Context(), `CREATE TRIGGER abort_report BEFORE UPDATE OF findings_json ON reviews
		BEGIN SELECT RAISE(ABORT, 'report unavailable'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(id, ReviewStatusPassed, &reviewcontracts.Result{Report: "clean"}); err == nil || !strings.Contains(err.Error(), "report unavailable") {
		t.Fatalf("lost save error: %v", err)
	}
	r, err := s.Get(id)
	if err != nil || r.Status != ReviewStatusFailed || r.Report != "" {
		t.Fatalf("after failure: %+v %v", r, err)
	}
	if next, err := s.Start("first"); err != nil || next <= id {
		t.Fatalf("retry after failed save: %d, %v", next, err)
	}
}
