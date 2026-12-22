package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type parallelSliceMockClient struct {
	mu      sync.Mutex
	handler func(prompt string)
}

func (c *parallelSliceMockClient) Chat(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	if len(messages) > 0 && c.handler != nil {
		c.handler(messages[len(messages)-1].Content)
	}
	return &types.RelayResponse{FinishReason: "end_turn", Content: "implemented slice"}, nil
}

func (c *parallelSliceMockClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	resp, err := c.Chat(ctx, messages, opts)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.RelayStreamEvent, 2)
	ch <- types.RelayStreamEvent{Type: "content", Content: resp.Content}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: resp.FinishReason}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func runSpecGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestRunSpecLoopParallelWorktreeFanOutAndMerge(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repoDir := t.TempDir()
	runSpecGit(t, repoDir, "init", "-b", "main")
	runSpecGit(t, repoDir, "config", "user.email", "test@example.com")
	runSpecGit(t, repoDir, "config", "user.name", "Reflect Test")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSpecGit(t, repoDir, "add", "README.md")
	runSpecGit(t, repoDir, "commit", "-m", "initial commit")

	specDir := filepath.Join(repoDir, ".reflect", "specs", "parallel-demo")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tasksContent := "# Tasks\n" +
		"- [ ] 1. implement module A (mod_a.go)\n" +
		"- [ ] 2. implement module B (mod_b.go)\n" +
		"- [ ] 3. integrate A and B (depends: 1, 2)\n"
	tasksPath := filepath.Join(specDir, "tasks.md")
	if err := os.WriteFile(tasksPath, []byte(tasksContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	seenDirs := make(map[string]string)

	res, err := RunSpecLoop(context.Background(), nil, SpecLoopConfig{
		Slug:     "parallel-demo",
		RepoDir:  repoDir,
		Parallel: true,
		SessionFactory: func(task spec.Task, _ int) (*Session, error) {
			client := &parallelSliceMockClient{
				handler: func(prompt string) {
					// Parse target worktree path from prompt header ("... in `<workDir>`.")
					idx := strings.Index(prompt, " in `")
					end := strings.Index(prompt[idx+5:], "`")
					dir := prompt[idx+5 : idx+5+end]
					mu.Lock()
					seenDirs[task.Description] = dir
					mu.Unlock()
					switch {
					case strings.Contains(task.Description, "module A"):
						_ = os.WriteFile(filepath.Join(dir, "mod_a.txt"), []byte("A=1\n"), 0o600)
					case strings.Contains(task.Description, "module B"):
						_ = os.WriteFile(filepath.Join(dir, "mod_b.txt"), []byte("B=2\n"), 0o600)
					default:
						_ = os.WriteFile(filepath.Join(dir, "integrated.txt"), []byte("A+B\n"), 0o600)
					}
				},
			}
			return NewSessionWithClient(client, "test", "mock-model", "sys", tool.NewRegistry(), false), nil
		},
		VerifyFn: func(_ context.Context, task spec.Task, dir string) (bool, string, error) {
			if strings.Contains(task.Description, "integrate") {
				// Sequential phase sees both merged files in main repoDir.
				if _, err := os.Stat(filepath.Join(dir, "mod_a.txt")); err != nil {
					return false, "missing mod_a.txt after merge", nil
				}
				if _, err := os.Stat(filepath.Join(dir, "mod_b.txt")); err != nil {
					return false, "missing mod_b.txt after merge", nil
				}
			}
			return true, "ok", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSpecLoop(Parallel): %v", err)
	}
	if res.StoppedReason != "all_tasks_complete" || res.CompletedCount != 3 || res.RemainingCount != 0 {
		t.Fatalf("unexpected parallel loop result: %+v", res)
	}

	// Parallel tasks ran in distinct isolated worktrees, NOT repoDir.
	dirA := seenDirs["1. implement module A (mod_a.go)"]
	dirB := seenDirs["2. implement module B (mod_b.go)"]
	dirInt := seenDirs["3. integrate A and B (depends: 1, 2)"]
	if dirA == repoDir || dirB == repoDir || dirA == dirB {
		t.Fatalf("expected isolated distinct worktrees for parallel tasks: A=%q B=%q repo=%q", dirA, dirB, repoDir)
	}
	if dirInt != repoDir {
		t.Fatalf("expected dependent task to run in main repoDir %q, got %q", repoDir, dirInt)
	}
	for _, fname := range []string{"mod_a.txt", "mod_b.txt", "integrated.txt"} {
		if _, err := os.Stat(filepath.Join(repoDir, fname)); err != nil {
			t.Fatalf("expected %s merged into main repoDir: %v", fname, err)
		}
	}
}

// A failed slice keeps its worktree for the user to look at. Running the loop
// again must neither delete it nor fail because of it.
func TestRunSpecLoopParallelCanRunAgainAfterAFailure(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repoDir := t.TempDir()
	runSpecGit(t, repoDir, "init", "-b", "main")
	runSpecGit(t, repoDir, "config", "user.email", "test@example.com")
	runSpecGit(t, repoDir, "config", "user.name", "Reflect Test")
	runSpecGit(t, repoDir, "commit", "--allow-empty", "-m", "initial commit")
	specDir := filepath.Join(repoDir, ".reflect", "specs", "demo")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tasks := "# Tasks\n- [ ] 1. implement module A (mod_a.go)\n- [ ] 2. implement module B (mod_b.go)\n"
	if err := os.WriteFile(filepath.Join(specDir, "tasks.md"), []byte(tasks), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(checksPass bool) SpecLoopResult {
		t.Helper()
		res, err := RunSpecLoop(t.Context(), nil, SpecLoopConfig{
			Slug: "demo", RepoDir: repoDir, Parallel: true, MaxRetriesPerTask: -1,
			SessionFactory: func(task spec.Task, _ int) (*Session, error) {
				client := &parallelSliceMockClient{handler: func(prompt string) {
					_, rest, _ := strings.Cut(prompt, " in `")
					dir, _, _ := strings.Cut(rest, "`")
					_ = os.WriteFile(filepath.Join(dir, "task"+task.Number+".txt"), []byte("work\n"), 0o600)
				}}
				return NewSessionWithClient(client, "test", "mock-model", "sys", tool.NewRegistry(), false), nil
			},
			VerifyFn: func(context.Context, spec.Task, string) (bool, string, error) { return checksPass, "checks", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	failed := run(false)
	if failed.FailedCount != 2 {
		t.Fatalf("first run = %+v", failed)
	}
	if again := run(true); again.CompletedCount != 2 {
		t.Errorf("the loop cannot run again: %+v", again)
	}
	for _, step := range failed.Steps {
		if _, err := os.Stat(filepath.Join(step.WorktreePath, "task"+step.Task.Number+".txt")); err != nil {
			t.Errorf("the failed slice's work was deleted: %v", err)
		}
	}
}
