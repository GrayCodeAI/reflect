package mission

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// scriptedModel answers each model call from the transcript it receives. It
// never answers if it returns nil.
type scriptedModel func(messages []types.RelayMessage) []types.RelayStreamEvent

func (m scriptedModel) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (m scriptedModel) StreamChatContinue(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	events := m(messages)
	ch := make(chan types.RelayStreamEvent, len(events))
	for _, ev := range events {
		ch <- ev
	}
	if events != nil {
		close(ch)
	}
	return &types.StreamResult{Events: ch}, nil
}

func (scriptedModel) ManagesResilience() bool { return true }

func bash(command string) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: "call_1", Name: "Bash", Arguments: map[string]any{"command": command}}},
		{Type: "done", StopReason: "tool_use"},
	}
}

func say(text string) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{{Type: "content", Content: text}, {Type: "done", StopReason: "end_turn"}}
}

// runCommandThenFinish is a worker that runs one command and reports success.
func runCommandThenFinish(command string) scriptedModel {
	return func(messages []types.RelayMessage) []types.RelayStreamEvent {
		if len(messages[len(messages)-1].ToolResults) > 0 {
			return say("The feature is finished.")
		}
		return bash(command)
	}
}

// missionWithModel returns a one-feature mission on a new repository whose
// workers use model.
func missionWithModel(t *testing.T, model scriptedModel) (*Mission, func(args ...string) string) {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.email", "reflect-test@example.com")
	git("config", "user.name", "reflect test")
	git("commit", "--allow-empty", "-m", "init")
	m := New("prompt", Config{
		RepoDir:          repo,
		RetryBaseBackoff: time.Millisecond,
		SessionFactory: func(_ context.Context, provider, modelName, prompt string, allowed []tool.Tool) (*engine.Session, error) {
			return engine.NewSessionWithClient(model, provider, modelName, prompt, tool.NewRegistry(allowed...), false), nil
		},
	})
	m.Features = []Feature{{ID: "feat-1", Description: "add the greeting", Status: FeaturePending}}
	t.Cleanup(func() { _ = m.Cleanup() })
	return m, git
}

// "Results are committed on separate branches for review/merge": the branch the
// mission prints must exist and hold everything the worker did.
func TestMissionKeepsFinishedWorkOnItsBranch(t *testing.T) {
	for name, command := range map[string]string{
		"committed by the worker": "echo hello > greeting.txt && git add greeting.txt && git commit -qm greeting",
		"left uncommitted":        "echo hello > greeting.txt",
	} {
		t.Run(name, func(t *testing.T) {
			m, git := missionWithModel(t, runCommandThenFinish(command))
			if err := m.Run(t.Context(), EngineWorker("test", "test-model", "system")); err != nil {
				t.Fatal(err)
			}
			feat := m.Features[0]
			if feat.Status != FeatureCompleted {
				t.Fatalf("feature = %+v", feat)
			}
			if got := git("branch", "--list", feat.Branch); got == "" {
				t.Fatalf("mission reports %s as completed, but the branch is gone", feat.Branch)
			}
			if got := git("show", feat.Branch+":greeting.txt"); got != "hello" {
				t.Fatalf("greeting.txt on %s = %q", feat.Branch, got)
			}
			if got := git("worktree", "list"); strings.Contains(got, "\n") {
				t.Fatalf("worker worktree left behind:\n%s", got)
			}
		})
	}
}

// A retry works in a fresh worktree. A model that is shown the failed attempt's
// edits takes them for done, so the retry must begin a new conversation.
func TestMissionRetryDoesNotTrustDiscardedWork(t *testing.T) {
	failed := false
	m, git := missionWithModel(t, func(messages []types.RelayMessage) []types.RelayStreamEvent {
		for _, msg := range messages {
			if len(msg.ToolUse) == 0 {
				continue
			}
			if !failed {
				failed = true
				return []types.RelayStreamEvent{{Type: "error", Error: "connection lost"}}
			}
			return say("The greeting is already written.")
		}
		return bash("echo hello > greeting.txt")
	})
	if err := m.Run(t.Context(), EngineWorker("test", "test-model", "system")); err != nil {
		t.Fatal(err)
	}
	feat := m.Features[0]
	if feat.Status != FeatureCompleted || feat.RetryCount != 1 {
		t.Fatalf("feature = %+v", feat)
	}
	if got := git("ls-tree", "--name-only", feat.Handoff.CommitID); got != "greeting.txt" {
		t.Fatalf("retry reported success without doing the work: files = %q", got)
	}
}

// A feature that failed verification may only become completed by a fix that
// was carried out and passes the same verification.
func TestMissionFixMustPassVerification(t *testing.T) {
	for name, tc := range map[string]struct {
		fixed    string
		status   Status
		attempts int
	}{
		"fix works":     {fixed: "hello", status: StatusCompleted, attempts: 1},
		"fix is no fix": {fixed: "hullo", status: StatusFailed, attempts: 2},
	} {
		t.Run(name, func(t *testing.T) {
			m, git := missionWithModel(t, func(messages []types.RelayMessage) []types.RelayStreamEvent {
				text := "helo"
				if strings.Contains(messages[len(messages)-1].Content, "greeting reads") {
					text = tc.fixed
				}
				return runCommandThenFinish("echo " + text + " > greeting.txt && git add greeting.txt && git commit -qm greeting")(messages)
			})
			m.Config.EnableVerifyPhase = true
			m.Config.MaxFixAttempts = 2
			worker := EngineWorker("test", "test-model", "system")
			err := m.RunStaged(
				t.Context(), worker,
				WithVerify(func(_ context.Context, _ *Feature, handoff *Handoff) (bool, string, error) {
					text := git("show", handoff.CommitID+":greeting.txt")
					return text == "hello", "greeting reads " + text, nil
				}),
				WithFix(func(ctx context.Context, feature *Feature, result string, handoff *Handoff) (*Handoff, error) {
					cfg := m.Config
					cfg.BaseBranch = handoff.CommitID
					feature.ExpectedBehavior = result
					return worker(ctx, feature, m.Dir, cfg)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			feat := m.Features[0]
			text := git("show", feat.Handoff.CommitID+":greeting.txt")
			if m.Status != tc.status || feat.FixAttempts != tc.attempts || text != tc.fixed {
				t.Fatalf("mission %s after %d fix(es) with greeting %q, want %s after %d with %q", m.Status, feat.FixAttempts, text, tc.status, tc.attempts, tc.fixed)
			}
			if got := git("show", feat.Branch+":greeting.txt"); got != tc.fixed {
				t.Fatalf("greeting.txt on %s = %q", feat.Branch, got)
			}
		})
	}
}

// The verdict is read from the validator's report, so a failure at its end must
// not be cut off.
func TestValidationReportIsComplete(t *testing.T) {
	report := "criterion 1: PASS (a.go:1)\n" + strings.Repeat("Checked another line of the implementation.\n", 20) + "criterion 2: FAIL (b.go:7)"
	m, git := missionWithModel(t, func([]types.RelayMessage) []types.RelayStreamEvent { return say(report) })
	feat := &m.Features[0]
	feat.Branch = "reflect-mission/x/feat-1/attempt-1"
	git("branch", feat.Branch)
	cfg := m.Config
	cfg.BaseBranch = git("rev-parse", feat.Branch)
	handoff, err := ReadOnlyValidationWorker("test", "test-model", "system")(t.Context(), feat, t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(handoff.Summary, "criterion 2: FAIL") {
		t.Errorf("the failed criterion is missing from the report: %q", handoff.Summary)
	}
	if got := git("branch", "--list", feat.Branch); got == "" {
		t.Error("validation deleted the branch it was asked to judge")
	}
}

func TestMissionWorkerOutOfTimeFails(t *testing.T) {
	m, git := missionWithModel(t, func([]types.RelayMessage) []types.RelayStreamEvent { return nil })
	m.Config.PerWorkerTimeout = 500 * time.Millisecond
	m.Config.MaxRetriesPerFeat = 1
	if err := m.Run(t.Context(), EngineWorker("test", "test-model", "system")); err != nil {
		t.Fatal(err)
	}
	if feat := m.Features[0]; feat.Status != FeatureFailed {
		t.Errorf("a worker that ran out of time is %q", feat.Status)
	}
	if got := git("worktree", "list"); strings.Contains(got, "\n") {
		t.Errorf("worker worktree left behind:\n%s", got)
	}
}
