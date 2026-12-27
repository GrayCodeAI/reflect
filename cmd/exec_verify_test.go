package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

func TestVerificationVisibleInCollapsedChat(t *testing.T) {
	for _, tc := range []struct {
		state engine.ToolState
		text  string
	}{
		{engine.ToolStateCompleted, "Verification passed in round 2 (go test ./...)."},
		{engine.ToolStateFailed, "parser.go:3 missing quote"},
	} {
		m := newTestChatModel()
		m.sessionID = ""
		next, _ := m.handleToolUse(toolUseMsg{name: "AutoVerify", id: "auto-verify-1", summary: "go test ./..."})
		next, _ = next.(chatModel).handleToolResult(toolResultMsg{name: "AutoVerify", id: "auto-verify-1", state: tc.state, content: tc.text})
		*m = next.(chatModel)
		got := stripANSI(m.assembleViewportContent(100))
		if !strings.Contains(got, "1 verification round") || !strings.Contains(got, tc.text) {
			t.Fatalf("collapsed activity=%q", got)
		}
	}
}

// Drive the actual offline harness and CLI exit path. No provider, API
// credentials, network listener or system project configuration is involved.
func TestExecVerifyOffline(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	newCommand := cliProject(t, "http://127.0.0.1:1")
	for _, tc := range []struct {
		name, settings string
		want           []verifyloop.Outcome
	}{
		{"no checks", "{}", []verifyloop.Outcome{verifyloop.OutcomeExhausted}},
		{"masked failure", `{"auto_lint_test_max_rounds":1,"test_command":["sh","-c","echo 'not ok 1 - parser'; echo '# fail 1'"]}`, []verifyloop.Outcome{verifyloop.OutcomeExhausted}},
		{"failed", `{"auto_lint_test_max_rounds":2,"test_command":["sh","-c","echo password=testSecret; exit 2"]}`, []verifyloop.Outcome{verifyloop.OutcomeFixNeeded, verifyloop.OutcomeExhausted}},
		{"retry", `{"test_command":["sh","-c","if test -f rechecked; then echo '1 passed'; else touch rechecked; echo '1 failed'; exit 1; fi"]}`, []verifyloop.Outcome{verifyloop.OutcomeFixNeeded, verifyloop.OutcomePassed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cmd := newCommand(ctx, "exec", "--ephemeral", "--json", "--verify", "--timeout", "1m", "repair this parser")
			cmd.Env = append(cmd.Env, "REFLECT_PROFILE=offline")
			config := filepath.Join(filepath.Dir(cmd.Dir), "config", "settings.json")
			if err := os.WriteFile(config, []byte(tc.settings), 0o600); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			var result ExecResult
			if parseErr := json.Unmarshal(out, &result); parseErr != nil {
				t.Fatalf("parse %v, exec %v, stdout=%s stderr=%s", parseErr, err, out, &stderr)
			}
			wantPass := tc.want[len(tc.want)-1] == verifyloop.OutcomePassed
			if (err == nil) != wantPass || (result.ExitCode == 0) != wantPass || (!wantPass && result.StopReason != string(engine.StopChecksFailed)) || strings.Contains(string(out), "testSecret") || len(result.Verification) != len(tc.want) {
				t.Fatalf("result %v, stdout=%s stderr=%s", err, out, &stderr)
			}
			for i, round := range result.Verification {
				if round.Outcome != tc.want[i] {
					t.Fatalf("round %d: %+v", i, round)
				}
			}
		})
	}
}
