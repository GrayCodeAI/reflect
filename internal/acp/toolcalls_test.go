package acp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	contracts "github.com/GrayCodeAI/relay-go/tools"
)

func newCounter() *atomic.Int32 { return new(atomic.Int32) }

func outcome(option string) any {
	return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option}}
}

func allow(rpcMessage) any { return outcome("allow") }

// story tells what the client saw of the tool calls, in order.
func story(t *testing.T, msgs []rpcMessage) []string {
	t.Helper()
	var out []string
	for _, m := range msgs {
		if m.Method == "session/request_permission" {
			var p struct{ ToolCall struct{ ToolCallID string } }
			if err := json.Unmarshal(m.Params, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, "ask "+p.ToolCall.ToolCallID)
		}
		for _, u := range updates(t, []rpcMessage{m}) {
			if kind := u["sessionUpdate"]; kind == "tool_call" || kind == "tool_call_update" {
				out = append(out, strings.TrimPrefix(kind.(string), "tool_")+" "+u["toolCallId"].(string)+" "+u["status"].(string))
			}
		}
	}
	return out
}

func TestPermissionRequestShowsTheCallFirst(t *testing.T) {
	runs := newCounter()
	model := &modelScript{turns: [][]types.RelayStreamEvent{calls("c1", "Bash", map[string]any{"command": "make deploy"}), says("done")}}
	c := connect(t, durableServer(t, model, countingTool{"Bash", runs}), allow)
	id := c.newSession(t.TempDir())
	c.prompt(id, "deploy")

	got := story(t, c.messages())
	// The event that announces the call races with the request about it, so
	// the call can start out running or waiting. It must be waiting when asked.
	if got[0] == "call c1 in_progress" && got[1] == "call_update c1 pending" {
		got = append([]string{"call c1 pending"}, got[2:]...)
	}
	want := []string{"call c1 pending", "ask c1", "call_update c1 in_progress", "call_update c1 completed"}
	if !slices.Equal(got, want) {
		t.Fatalf("the client saw %q, want %q", got, want)
	}
	request := c.until("permission request", func(m rpcMessage) bool { return m.Method == "session/request_permission" })
	var p struct {
		ToolCall struct {
			Kind     string
			RawInput struct{ Command string }
		}
	}
	if err := json.Unmarshal(request.Params, &p); err != nil || p.ToolCall.RawInput.Command != "make deploy" || p.ToolCall.Kind != "execute" {
		t.Fatalf("the request shows %+v, %v", p, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("ran %d times", runs.Load())
	}
}

func TestRejectedCallFailsAndDoesNotRun(t *testing.T) {
	runs := newCounter()
	model := &modelScript{turns: [][]types.RelayStreamEvent{calls("c1", "Bash", map[string]any{"command": "make deploy"}), says("ok")}}
	c := connect(t, durableServer(t, model, countingTool{"Bash", runs}), func(rpcMessage) any { return outcome("reject") })
	c.prompt(c.newSession(t.TempDir()), "deploy")
	got := story(t, c.messages())
	if last := got[len(got)-1]; last != "call_update c1 failed" || slices.Contains(got[1:], "call_update c1 in_progress") {
		t.Fatalf("the client saw %q", got)
	}
	if runs.Load() != 0 {
		t.Fatal("a rejected call ran")
	}
}

// diffsOf are the diffs in a call's content, as "path: old -> new".
func diffsOf(call map[string]any) []string {
	var out []string
	content, _ := call["content"].([]any)
	for _, item := range content {
		if d := item.(map[string]any); d["type"] == "diff" {
			old, ok := d["oldText"].(string)
			if !ok {
				old = "(none)"
			}
			out = append(out, filepath.Base(d["path"].(string))+": "+old+" -> "+d["newText"].(string))
		}
	}
	return out
}

func permissionCalls(t *testing.T, msgs []rpcMessage) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range msgs {
		if m.Method == "session/request_permission" {
			var p struct{ ToolCall map[string]any }
			if err := json.Unmarshal(m.Params, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p.ToolCall)
		}
	}
	return out
}

func TestEditsShowTheirChangeBeforeAndAfter(t *testing.T) {
	dir := resolved(t, t.TempDir())
	path := filepath.Join(dir, "price.go")
	if err := os.WriteFile(path, []byte("a\nif n > 10 {\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := &modelScript{turns: [][]types.RelayStreamEvent{
		calls("r", "Read", map[string]any{"path": path}),
		calls("e", "Edit", map[string]any{"path": path, "old_str": "n > 10", "new_str": "n >= 10"}),
		calls("w", "Write", map[string]any{"path": filepath.Join(dir, "new.go"), "content": "package shop\n"}),
		calls("o", "Write", map[string]any{"path": path, "content": "a\nb\n"}),
		says("done"),
	}}
	srv := durableServer(t, model, tool.FileReadTool{}, tool.FileEditTool{}, tool.FileWriteTool{})
	c := connect(t, srv, allow)
	id := c.newSession(dir)
	c.ok("session/set_config_option", setOption(id, "approvals", "manual"), nil)
	if reason := c.prompt(id, "fix it"); reason != "end_turn" {
		t.Fatalf("stop reason %q", reason)
	}

	asked := map[string][]string{}
	for _, call := range permissionCalls(t, c.messages()) {
		asked[call["toolCallId"].(string)] = diffsOf(call)
	}
	wantAsked := map[string][]string{
		"r": nil,
		"e": {"price.go: n > 10 -> n >= 10"},
		"w": {"new.go: (none) -> package shop\n"},
		"o": {"price.go: a\nif n >= 10 {\nb\n -> a\nb\n"},
	}
	for call, want := range wantAsked {
		if !slices.Equal(asked[call], want) {
			t.Errorf("the request for %s shows %q, want %q", call, asked[call], want)
		}
	}
	for call, want := range map[string]string{
		"e": "price.go: a\nif n > 10 {\nb\n -> a\nif n >= 10 {\nb\n",
		"w": "new.go: (none) -> package shop\n",
		"o": "price.go: a\nif n >= 10 {\nb\n -> a\nb\n",
	} {
		done := c.updated("result of "+call, func(u map[string]any) bool { return u["toolCallId"] == call && u["status"] == "completed" })
		if got := diffsOf(done); !slices.Equal(got, []string{want}) {
			t.Errorf("the result of %s shows %q, want %q", call, got, want)
		}
	}
}

func TestInputDiffs(t *testing.T) {
	for name, tc := range map[string]struct {
		input map[string]any
		want  []string
	}{
		"Edit":           {map[string]any{"file_path": "a.go", "old_string": "x", "new_string": "y"}, []string{"a.go: x -> y"}},
		"MultiEdit":      {map[string]any{"file_path": "a.go", "edits": []any{map[string]any{"old_string": "x", "new_string": "y"}, map[string]any{"old_string": "1", "new_string": ""}}}, []string{"a.go: x -> y", "a.go: 1 -> "}},
		"StructuredEdit": {map[string]any{"path": "a.go", "blocks": []any{map[string]any{"search": "x", "replace": "y"}}}, []string{"a.go: x -> y"}},
		"Patch":          {map[string]any{"patch": "*** Begin Patch\n*** Update File: a.go\n@@@ func f() @@@\n- x\n+ y\n*** Create File: b.go\n@@@  @@@\n+ new\n*** End Patch"}, []string{"a.go: func f()\nx -> func f()\ny", "b.go: (none) -> new"}},
		"Write":          {map[string]any{"path": "a.go", "content": "x"}, nil},
		"Bash":           {map[string]any{"command": "x", "old_str": "a", "new_str": "b"}, nil},
	} {
		got := diffsOf(map[string]any{"content": inputDiffs(name, "/work", tc.input)})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Some providers number their calls from the start in every answer.
func TestRepeatedProviderIDsStayApart(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{
		calls("call_0", "Read", nil), calls("call_0", "Read", nil), calls("", "Read", nil), says("done"), // turn 1
		says("Title"),
		calls("call_0", "Read", nil), says("done"), // turn 2, after closing and loading
	}}
	srv := durableServer(t, model, countingTool{"Read", newCounter()})
	c := connect(t, srv, allow)
	id := c.newSession(t.TempDir())
	c.prompt(id, "read")
	c.updated("title", func(u map[string]any) bool { return u["title"] == "Title" })
	c.ok("session/close", map[string]any{"sessionId": id}, nil)
	c.ok("session/resume", map[string]any{"sessionId": id}, nil)
	c.prompt(id, "read again")
	var ids []string
	for _, u := range c.updates("tool_call") {
		ids = append(ids, u["toolCallId"].(string))
	}
	if len(ids) != 4 || ids[0] != "call_0" || slices.Contains(ids, "") {
		t.Fatalf("calls have the IDs %q", ids)
	}
	finished := map[string]int{}
	for _, u := range c.updates("tool_call_update") {
		if u["status"] == "completed" {
			finished[u["toolCallId"].(string)]++
		}
	}
	// Each of the four has its own ID if each finished once.
	for _, id := range ids {
		if finished[id] != 1 {
			t.Errorf("call %s finished %d times, IDs are %q", id, finished[id], ids)
		}
	}
}

func TestCallsRemovedFromTheConversationStillCount(t *testing.T) {
	srv := durableServer(t, nil)
	sess, err := srv.buildSession(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	use := []types.ToolCall{{ID: "a", Name: "Read"}}
	sess.Persistence().AppendAssistantJournaled(types.RelayMessage{Role: "assistant", ToolUse: use})
	sess.Persistence().SetRawMessages(nil)
	if got := earlierCalls(sess)["a"]; got != 1 {
		t.Fatalf("counted %d calls", got)
	}
}

// Results without a call are checks that Reflect ran by itself.
func TestResultWithoutACallIsACallOfItsOwn(t *testing.T) {
	srv := durableServer(t, nil)
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	for _, state := range []engine.ToolState{engine.ToolStateFailed, engine.ToolStateCompleted} {
		srv.finishCall(id, srv.lookupSession(id), engine.StreamEvent{Type: "tool_result", ToolName: "AutoVerify", ToolState: state, Content: "go test"})
	}
	c.updated("second check", func(u map[string]any) bool { return u["status"] == "completed" })
	got := c.updates("tool_call")
	if len(got) != 2 || got[0]["toolCallId"] == "" || got[0]["toolCallId"] == got[1]["toolCallId"] ||
		got[0]["status"] != "failed" || got[0]["title"] != "Automatic checks" || got[0]["kind"] != "execute" {
		t.Fatalf("checks = %v", got)
	}
}

func TestVerificationFailureReachesACPClient(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("Ready.")}}
	srv := durableServer(t, model)
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	srv.lookupSession(id).sess.SetVerifyLoopConfig(verifyloop.Config{
		RequireTests: true, MaxRounds: 1, TestCommand: []string{"sh", "-c", "echo 'parser.go:3 missing quote'; exit 1"},
	})
	c.prompt(id, "repair the parser")
	calls := c.updates("tool_call", "tool_call_update")
	if len(calls) != 2 || calls[0]["title"] != "Automatic checks" || calls[1]["status"] != "failed" || calls[0]["toolCallId"] != calls[1]["toolCallId"] {
		t.Fatalf("checks=%+v", calls)
	}
	answer, err := json.Marshal(c.updates("agent_message_chunk"))
	if err != nil || !strings.Contains(string(answer), "Verification stopped") || !strings.Contains(string(answer), "parser.go:3 missing quote") {
		t.Fatalf("answer=%s, err=%v", answer, err)
	}
}

func TestVerificationAfterAnEditFeedsBackAndRechecksTheRepair(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	dir := resolved(t, t.TempDir())
	path := filepath.Join(dir, "answer.txt")
	model := &modelScript{turns: [][]types.RelayStreamEvent{
		calls("first", "Write", map[string]any{"path": path, "content": "41\n"}),
		says("First attempt."),
		calls("repair", "Write", map[string]any{"path": path, "content": "42\n"}),
		says("Corrected."),
	}}
	srv := durableServer(t, model, tool.FileWriteTool{})
	c := connect(t, srv, allow)
	id := c.newSession(dir)
	as := srv.lookupSession(id)
	as.setTitle("Repair test", true) // exclude the background title request from model calls
	as.sess.SetVerifyLoopConfig(verifyloop.Config{
		AutoTest: true, MaxRounds: 2,
		TestCommand: []string{"sh", "-c", `read -r answer < answer.txt && test "$answer" = 42 || { echo "wrong answer password=exampleSecret"; exit 1; }`},
	})
	if reason := c.prompt(id, "write the answer to the file"); reason != "end_turn" {
		t.Fatalf("stop reason %q", reason)
	}
	var checks []string
	for _, u := range c.updates("tool_call_update") {
		if strings.HasPrefix(u["toolCallId"].(string), "auto-verify-") {
			checks = append(checks, u["status"].(string))
		}
	}
	if !slices.Equal(checks, []string{"failed", "completed"}) {
		t.Fatalf("verification results = %v", checks)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.seen) != 4 {
		t.Fatalf("model calls = %d", len(model.seen))
	}
	repair, err := json.Marshal(model.seen[2])
	if err != nil || !strings.Contains(string(repair), "wrong answer") || strings.Contains(string(repair), "exampleSecret") {
		t.Fatalf("repair prompt missing redacted diagnostic, err=%v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "42\n" {
		t.Fatalf("answer=%q, err=%v", got, err)
	}
}

// blockingTool runs until its turn is cancelled.
type blockingTool struct {
	countingTool
	started chan struct{}
}

func (b blockingTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	close(b.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestCancelledTurnLeavesNoCallRunning(t *testing.T) {
	started := make(chan struct{})
	model := &modelScript{turns: [][]types.RelayStreamEvent{calls("c1", "Bash", map[string]any{"command": "sleep 100"}), says("no")}}
	c := connect(t, durableServer(t, model, blockingTool{countingTool{"Bash", newCounter()}, started}), allow)
	id := c.newSession(t.TempDir())
	turn := c.begin("session/prompt", promptOf(id, "wait"))
	<-started
	c.send(rpcMessage{JSONRPC: "2.0", Method: "session/cancel", Params: mustRaw(map[string]any{"sessionId": id})})
	var got struct{ StopReason string }
	if err := json.Unmarshal(c.reply(turn).Result, &got); err != nil || got.StopReason != "cancelled" {
		t.Fatalf("stop reason %q, %v", got.StopReason, err)
	}
	msgs := c.messages()
	reply := slices.IndexFunc(msgs, func(m rpcMessage) bool { return m.Method == "" && hasID(m, turn) })
	seen := story(t, msgs[:reply])
	if last := seen[len(seen)-1]; last != "call_update c1 failed" {
		t.Fatalf("before the reply the client saw %q", seen)
	}
}

func TestReplayShowsWhatEditsChanged(t *testing.T) {
	srv := durableServer(t, nil)
	edit := func(id string) contracts.ToolCall {
		return contracts.ToolCall{ID: id, Name: "Edit", Arguments: map[string]any{"path": "a.go", "old_str": "x", "new_str": "y"}}
	}
	save(t, &session.Session{ID: "saved", CWD: t.TempDir(), Messages: []session.Message{
		{Role: "user", Content: "fix"},
		{Role: "assistant", ToolUse: []contracts.ToolCall{edit("good"), edit("bad")}},
		{Role: "user", ToolResults: []contracts.ToolResult{{ToolUseID: "good", Content: "ok"}, {ToolUseID: "bad", Content: "no match", IsError: true}}},
	}})
	c := connect(t, srv, nil)
	c.ok("session/load", map[string]any{"sessionId": "saved"}, nil)
	replayed := c.updates("tool_call")
	if len(replayed) != 2 || !slices.Equal(diffsOf(replayed[0]), []string{"a.go: x -> y"}) || diffsOf(replayed[1]) != nil {
		t.Fatalf("replayed %v", replayed)
	}
}
