package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type specLoopRecordingClient struct {
	inner   ChatClient
	mu      sync.Mutex
	prompts [][]types.RelayMessage
}

func (r *specLoopRecordingClient) Chat(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	r.record(messages)
	return r.inner.Chat(ctx, messages, opts)
}

func (r *specLoopRecordingClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	r.record(messages)
	return r.inner.StreamChatContinue(ctx, messages, opts, cfg)
}

func (r *specLoopRecordingClient) record(messages []types.RelayMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := append([]types.RelayMessage(nil), messages...)
	r.prompts = append(r.prompts, copied)
}

func setupSpecLoopFixture(t *testing.T, tasksContent string) (repoDir, tasksPath string, base *Session, rec *specLoopRecordingClient) {
	t.Helper()
	storage.SetTestDirs(t, t.TempDir())
	repoDir = t.TempDir()
	specDir := filepath.Join(repoDir, ".reflect", "specs", "demo-spec")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("# Spec\nBuild demo."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "learnings.md"), []byte("# Learnings\n- Keep slices small.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tasksPath = filepath.Join(specDir, "tasks.md")
	if err := os.WriteFile(tasksPath, []byte(tasksContent), 0o600); err != nil {
		t.Fatal(err)
	}

	rec = &specLoopRecordingClient{inner: NewMockClientForTest()}
	base = NewSessionWithClient(rec, "test", "mock-model", "system", tool.NewRegistry(), false)
	base.SetWorkingDir(repoDir)
	return repoDir, tasksPath, base, rec
}

func TestRunSpecLoopFreshContextAndMarksTasksOnVerify(t *testing.T) {
	tasksContent := "# Tasks\n\n## Phase 1\n- [ ] implement storage\n- [ ] implement handler\n"
	repoDir, tasksPath, base, rec := setupSpecLoopFixture(t, tasksContent)

	var verifiedTasks []string
	res, err := RunSpecLoop(context.Background(), base, SpecLoopConfig{
		Slug:    "demo-spec",
		RepoDir: repoDir,
		VerifyFn: func(_ context.Context, task spec.Task, _ string) (bool, string, error) {
			verifiedTasks = append(verifiedTasks, task.Description)
			return true, "ok", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSpecLoop: %v", err)
	}
	if res.StoppedReason != "all_tasks_complete" {
		t.Fatalf("StoppedReason = %q, want all_tasks_complete", res.StoppedReason)
	}
	if res.CompletedCount != 2 || res.RemainingCount != 0 {
		t.Fatalf("Completed=%d Remaining=%d, want 2/0", res.CompletedCount, res.RemainingCount)
	}
	if len(verifiedTasks) != 2 || verifiedTasks[0] != "implement storage" || verifiedTasks[1] != "implement handler" {
		t.Fatalf("unexpected verified tasks: %v", verifiedTasks)
	}

	// Verify fresh context isolation: each recorded prompt history starts with
	// only 1 user message (the slice prompt) and never carries the previous slice.
	rec.mu.Lock()
	prompts := append([][]types.RelayMessage(nil), rec.prompts...)
	rec.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("got %d LLM calls, want 2", len(prompts))
	}
	for i, msgs := range prompts {
		userCount := 0
		for _, m := range msgs {
			if m.Role == "user" {
				userCount++
			}
		}
		if userCount != 1 {
			t.Fatalf("slice %d had %d user messages (expected fresh context with 1)", i, userCount)
		}
	}
	if !strings.Contains(prompts[1][len(prompts[1])-1].Content, "implement handler") ||
		strings.Contains(prompts[1][len(prompts[1])-1].Content, "Task: implement storage") {
		t.Fatalf("second slice prompt should isolate task 2 cleanly, got:\n%s", prompts[1][len(prompts[1])-1].Content)
	}

	after, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "- [ ]") {
		t.Fatalf("expected all checkboxes marked [x], got:\n%s", after)
	}
}

func TestRunSpecLoopVerifyRetryAndCap(t *testing.T) {
	tasksContent := "# Tasks\n- [ ] failing slice\n- [ ] second slice\n"
	repoDir, tasksPath, base, rec := setupSpecLoopFixture(t, tasksContent)

	attempt := 0
	res, err := RunSpecLoop(context.Background(), base, SpecLoopConfig{
		Slug:              "demo-spec",
		RepoDir:           repoDir,
		MaxRetriesPerTask: 1, // 2 attempts total
		VerifyFn: func(_ context.Context, _ spec.Task, _ string) (bool, string, error) {
			attempt++
			return false, "FAIL: assertion failed on attempt", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSpecLoop: %v", err)
	}
	if attempt != 2 {
		t.Fatalf("verify attempts = %d, want 2", attempt)
	}
	if res.StoppedReason != "verify_failed" {
		t.Fatalf("StoppedReason = %q, want verify_failed", res.StoppedReason)
	}
	if res.CompletedCount != 0 || res.FailedCount != 1 || res.RemainingCount != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}

	// Retry prompt should inject previous failure detail into the new fresh context.
	rec.mu.Lock()
	prompts := append([][]types.RelayMessage(nil), rec.prompts...)
	rec.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("got %d LLM calls, want 2", len(prompts))
	}
	retryUserMsg := prompts[1][len(prompts[1])-1].Content
	if !strings.Contains(retryUserMsg, "assertion failed on attempt") {
		t.Fatalf("expected failure context injected on retry, got:\n%s", retryUserMsg)
	}

	after, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "- [x]") {
		t.Fatalf("failed task must stay unchecked, got:\n%s", after)
	}
}

func TestRunSpecLoopVerifyRetrySucceedsAndRespectsMaxTasks(t *testing.T) {
	tasksContent := "# Tasks\n- [ ] task one\n- [ ] task two\n"
	repoDir, tasksPath, base, _ := setupSpecLoopFixture(t, tasksContent)

	attempt := 0
	res, err := RunSpecLoop(context.Background(), base, SpecLoopConfig{
		Slug:              "demo-spec",
		RepoDir:           repoDir,
		MaxTasks:          1,
		MaxRetriesPerTask: 2,
		VerifyFn: func(_ context.Context, _ spec.Task, _ string) (bool, string, error) {
			attempt++
			if attempt == 1 {
				return false, "compile error", nil
			}
			return true, "tests green", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSpecLoop: %v", err)
	}
	if res.StoppedReason != "max_tasks_reached" {
		t.Fatalf("StoppedReason = %q, want max_tasks_reached", res.StoppedReason)
	}
	if res.CompletedCount != 1 || res.RemainingCount != 1 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if len(res.Steps) != 1 || res.Steps[0].Attempts != 2 || !res.Steps[0].Verified {
		t.Fatalf("unexpected step record: %+v", res.Steps)
	}

	after, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "- [x] task one") || !strings.Contains(string(after), "- [ ] task two") {
		t.Fatalf("unexpected tasks.md state:\n%s", after)
	}
}

func TestRunSpecLoopVerifyCmdShellBackpressure(t *testing.T) {
	tasksContent := "# Tasks\n- [ ] shell verified\n"
	repoDir, _, base, _ := setupSpecLoopFixture(t, tasksContent)

	res, err := RunSpecLoop(context.Background(), base, SpecLoopConfig{
		Slug:      "demo-spec",
		RepoDir:   repoDir,
		VerifyCmd: "true",
	})
	if err != nil {
		t.Fatalf("RunSpecLoop: %v", err)
	}
	if res.StoppedReason != "all_tasks_complete" || res.CompletedCount != 1 {
		t.Fatalf("expected completion with VerifyCmd, got %+v", res)
	}
}
