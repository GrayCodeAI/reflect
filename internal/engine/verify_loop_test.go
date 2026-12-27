package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// writeEngineStatefulLint writes the same style of stateful fake-lint
// script used by the verifyloop tests: fails (exit 3) for the first
// failUntil runs counted in counterPath, then passes.
func writeEngineStatefulLint(t *testing.T, dir, failUntil string) (script, counter string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	script = filepath.Join(dir, "fake-lint.sh")
	counter = filepath.Join(dir, "lint-count")
	body := "#!/bin/sh\n" +
		"c=$(cat \"$1\" 2>/dev/null || echo 0)\n" +
		"c=$((c+1))\n" +
		"printf %s \"$c\" > \"$1\"\n" +
		"if [ \"$c\" -le \"$2\" ]; then echo \"lint error: engine bad thing (attempt $c)\"; exit 3; fi\n" +
		"echo \"lint clean\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, counter
}

func TestPostEditVerifyDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "1")
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)

	var cycle *verifyloop.Cycle
	outcome, _ := sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomeNoChecks {
		t.Fatalf("outcome = %v, want no_checks when auto_lint/auto_test unset", outcome)
	}
	if cycle != nil {
		t.Fatal("disabled verify must not create a cycle")
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("disabled verify must not execute the lint command")
	}
	_ = script
}

func TestPostEditVerifyFixNeededThenPassed(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "1")
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)
	sess.SetVerifyLoopConfig(verifyloop.Config{
		AutoLint:    true,
		LintCommand: []string{"sh", script, counter, "1"},
	})

	var cycle *verifyloop.Cycle
	outcome, round := sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomeFixNeeded {
		t.Fatalf("first outcome = %v, want fix_needed", outcome)
	}
	if round.Passed || !strings.Contains(cycle.Feedback(round), "lint error") {
		t.Fatalf("feedback = %q", cycle.Feedback(round))
	}

	// Model "fixes" (script now passes on attempt 2): recheck passes.
	outcome, round = sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomePassed || !round.Passed {
		t.Fatalf("second outcome = %v round=%+v, want passed", outcome, round)
	}
}

func TestPostEditVerifyCapExceededSummary(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "99") // never passes
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)
	sess.SetVerifyLoopConfig(verifyloop.Config{
		AutoLint:    true,
		MaxRounds:   2,
		LintCommand: []string{"sh", script, counter, "99"},
	})

	var cycle *verifyloop.Cycle
	if got, _ := sess.postEditVerify(context.Background(), &cycle); got != verifyloop.OutcomeFixNeeded {
		t.Fatalf("first outcome = %v", got)
	}
	got, _ := sess.postEditVerify(context.Background(), &cycle)
	if got != verifyloop.OutcomeExhausted {
		t.Fatalf("second outcome = %v, want exhausted at cap=2", got)
	}
	summary := sess.verifyExhaustionSummary(context.Background(), cycle)
	if !strings.Contains(summary, "max rounds") {
		t.Fatalf("plain summary must name the cap, got:\n%s", summary)
	}
	// Counter proves the loop stopped: exactly 2 runs, a third Observe on a
	// concluded cycle must not execute again.
	if got, _ := sess.postEditVerify(context.Background(), &cycle); got != verifyloop.OutcomeExhausted {
		t.Fatalf("concluded cycle outcome = %v", got)
	}
	data, _ := os.ReadFile(counter)
	if strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("lint ran %q times, want exactly 2 (cap)", strings.TrimSpace(string(data)))
	}
}

func TestVerificationEditRequiresSuccessfulMutation(t *testing.T) {
	for _, name := range []string{"Write", "Edit", "NotebookEdit", "MultiEdit", "StructuredEdit", "Patch", "Bash", "StrReplaceEditor"} {
		r := toolExecResult{state: ToolStateCompleted, tc: types.ToolCall{Name: name, Arguments: map[string]any{"command": "echo x > file"}}}
		if !verificationEdit(r) {
			t.Errorf("%s did not trigger verification", name)
		}
		r.state = ToolStateFailed
		if verificationEdit(r) {
			t.Errorf("failed %s triggered verification", name)
		}
	}
	for name, command := range map[string]string{"Read": "", "Bash": "ls", "StrReplaceEditor": "view"} {
		r := toolExecResult{state: ToolStateCompleted, tc: types.ToolCall{Name: name, Arguments: map[string]any{"command": command}}}
		if verificationEdit(r) {
			t.Errorf("read-only %s triggered verification", name)
		}
	}
}

func TestStreamVerificationInterrupted(t *testing.T) {
	for _, want := range []StopReason{StopCancelled, StopTimeout} {
		t.Run(string(want), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			chat := &turnsClient{turns: [][]types.RelayStreamEvent{answer("first", "stop")}}
			s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
			s.SetWorkingDir(t.TempDir())
			s.SetTestClient(chat)
			cfg := verifyloop.Config{RequireTests: true, TestCommand: []string{"go", "test"}}
			if want == StopTimeout {
				cfg.MaxWallClock = 100 * time.Millisecond
			}
			s.SetVerifyLoopConfig(cfg)
			s.verifyExec = func(ctx context.Context, _ string, _ []string) (string, int, error) {
				if want == StopCancelled {
					cancel()
				}
				<-ctx.Done()
				return "", -1, ctx.Err()
			}
			s.AddUser("repair the parser")
			stream, err := s.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var results, done int
			for ev := range stream {
				if ev.Type == "done" {
					done++
					if ev.StopReason != want {
						t.Fatalf("stop=%s, want %s", ev.StopReason, want)
					}
				}
				if ev.Verification != nil {
					results++
					if ev.Verification.Passed || ev.ToolState != ToolStateTimedOut && ev.ToolState != ToolStateCancelled {
						t.Fatalf("unexpected result %+v", ev)
					}
				}
			}
			if results != 1 || done != 1 || chat.calls != 1 {
				t.Fatalf("results=%d, done=%d, model calls=%d", results, done, chat.calls)
			}
		})
	}
}

func TestStreamVerificationRequiresCheckAndHonorsPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		dry  bool
		exit int
		want int
		stop StopReason
	}{
		{"repair", false, 0, 2, StopEndTurn},
		{"limit", false, 2, 2, StopChecksFailed},
		{"policy", true, 0, 0, StopChecksFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			chat := &turnsClient{turns: [][]types.RelayStreamEvent{answer("first", "stop"), answer("second", "stop")}}
			s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
			s.SetWorkingDir(dir)
			s.SetTestClient(chat)
			s.PermSvc().SetDryRun(tc.dry)
			s.SetVerifyLoopConfig(verifyloop.Config{RequireTests: true, TestCommand: []string{"go", "test", "./..."}, MaxRounds: 2})
			runs := 0
			s.verifyExec = func(ctx context.Context, cwd string, args []string) (string, int, error) {
				if cwd != dir {
					t.Errorf("ran in %q", cwd)
				}
				runs++
				if runs == 1 {
					return "failure password=synthetic123", 2, nil
				}
				return "ok example.com/parser", tc.exit, nil
			}
			s.AddUser("please repair the parser")
			stream, err := s.Stream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var stop StopReason
			var id string
			var rounds []verifyloop.RoundResult
			for ev := range stream {
				if ev.Type == "done" {
					stop = ev.StopReason
				}
				if ev.ToolName == "AutoVerify" {
					switch ev.Type {
					case "tool_use":
						id = ev.ToolID
					case "tool_result":
						if ev.ToolID == "" || id != ev.ToolID || ev.Verification == nil || strings.Contains(ev.Content, "synthetic123") {
							t.Fatalf("unpaired or unsafe event: %+v", ev)
						}
						id = ""
						rounds = append(rounds, *ev.Verification)
					}
				}
			}
			if stop != tc.stop || runs != tc.want || len(rounds) != chat.calls || id != "" {
				t.Fatalf("stop=%s calls=%d runs=%d rounds=%+v", stop, chat.calls, runs, rounds)
			}
			if tc.want == 2 && rounds[0].Outcome != verifyloop.OutcomeFixNeeded {
				t.Fatalf("rounds=%+v", rounds)
			}
		})
	}
}
