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

// scriptedModel answers each model call from the transcript it receives.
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
	close(ch)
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
