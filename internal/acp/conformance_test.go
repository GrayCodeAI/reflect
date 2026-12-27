package acp

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	contracts "github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

// ACP: an agent that doesn't support the version the client asks for MUST
// answer with the latest one it supports; the client then decides whether to
// go on.
func TestConformance_InitializeNamesTheSupportedVersion(t *testing.T) {
	for _, version := range []string{"2", "0", "99"} {
		msgs := runServer(t, testFactory, []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":` + version + `}}`,
		})
		if len(msgs) != 1 || msgs[0].Error != nil {
			t.Fatalf("version %s: want one reply without an error, got %+v", version, msgs)
		}
		var reply struct {
			ProtocolVersion int `json:"protocolVersion"`
		}
		if err := json.Unmarshal(msgs[0].Result, &reply); err != nil || reply.ProtocolVersion != 1 {
			t.Fatalf("version %s: reply names version %d, want 1", version, reply.ProtocolVersion)
		}
	}
	msgs := runServer(t, testFactory, []string{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1"}}`})
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != errCodeInvalidParams {
		t.Fatalf("a version that is no number got %+v, want invalid params", msgs)
	}
}

func TestConformance_InitializeV1Shape(t *testing.T) {
	msgs := runServer(t, testFactory, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`,
	})
	if len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("v1 initialize failed: %+v", msgs)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(msgs[0].Result, &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["protocolVersion"]) != "1" {
		t.Fatalf("protocolVersion = %s, want 1", raw["protocolVersion"])
	}
	if _, ok := raw["authMethods"]; !ok {
		t.Fatal("authMethods must be present (empty) in v1 initialize response")
	}
	if _, ok := raw["agentCapabilities"]; !ok {
		t.Fatal("agentCapabilities missing")
	}
}

// Unknown (e.g. v2-preview) methods are rejected gracefully with
// method-not-found when they carry an id, and dropped as notifications.
func TestConformance_UnknownMethodGraceful(t *testing.T) {
	msgs := runServer(t, testFactory, []string{
		`{"jsonrpc":"2.0","id":7,"method":"session/set_model","params":{"sessionId":"x","modelId":"m"}}`,
		`{"jsonrpc":"2.0","method":"session/set_model","params":{"sessionId":"x"}}`,
	})
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != errCodeMethodNotFound {
		t.Fatalf("expected single method-not-found, got %+v", msgs)
	}
}

// The ACP v1 wire name session/set_mode (modeId) works alongside reflect's
// session/setMode alias.
func TestConformance_SetModeSpecAlias(t *testing.T) {
	// sess_1 is the id the non-workspace test factory assigns first.
	msgs := runServer(t, testFactory, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":"sess_1","modeId":"review"}}`,
	})
	var sawReply, sawNotify bool
	for _, m := range msgs {
		if hasID(m, 3) {
			sawReply = true
			var r struct {
				WorkMode string `json:"workMode"`
			}
			_ = json.Unmarshal(m.Result, &r)
			if r.WorkMode != "review" {
				t.Fatalf("set_mode workMode = %q, want review", r.WorkMode)
			}
		}
		if m.Method == "session/update" && strings.Contains(string(m.Params), "current_mode_update") {
			sawNotify = true
		}
	}
	if !sawReply || !sawNotify {
		t.Fatalf("set_mode reply=%v notify=%v in %+v", sawReply, sawNotify, msgs)
	}
}

// session/cancel is a notification in ACP v1, but a client that sends an id
// gets an acknowledgement instead of hanging.
func TestConformance_CancelWithIDReplies(t *testing.T) {
	msgs := runServer(t, testFactory, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/cancel","params":{"sessionId":"sess_1"}}`,
	})
	found := false
	for _, m := range msgs {
		if hasID(m, 3) {
			found = true
			if m.Error != nil {
				t.Fatalf("cancel reply error: %+v", m.Error)
			}
		}
	}
	if !found {
		t.Fatalf("cancel with id received no reply: %+v", msgs)
	}
}

func TestConformance_ParseErrorHasNullID(t *testing.T) {
	msgs := runServer(t, testFactory, []string{`{not json`})
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != errCodeParseError {
		t.Fatalf("parse error shape wrong: %+v", msgs)
	}
	if string(msgs[0].ID) != "null" {
		t.Fatalf("parse error id = %q, want null", msgs[0].ID)
	}
}

func TestConformance_ToolCallKindAndStatus(t *testing.T) {
	kinds := map[string]string{
		"Read": "read", "Grep": "search", "Write": "edit", "Edit": "edit",
		"Delete": "delete", "Bash": "execute", "WebFetch": "fetch",
		"mcp__srv__deploy": "other", "SomethingNew": "other",
	}
	for tool, want := range kinds {
		if got := toolCallKind(tool); got != want {
			t.Errorf("toolCallKind(%q) = %q, want %q", tool, got, want)
		}
	}
	if got := toolCallStatus(engine.ToolStateFailed); got != "failed" {
		t.Errorf("failed state status = %q", got)
	}
	if got := toolCallStatus(engine.ToolStateCompleted); got != "completed" {
		t.Errorf("completed state status = %q", got)
	}
	if got := toolCallStatus(engine.ToolStateCancelled); got != "failed" {
		t.Errorf("cancelled state status = %q, want failed", got)
	}
}

// request_permission mapping: engine PermissionRequest -> ACP params with
// allow_once/allow_always/reject_once/reject_always options (the engine
// callback is bool-only; *_always records a session-scoped exact remembered
// rule in permissionFnFor), and ACP outcome -> bool, fail-closed on cancel/error.
func TestConformance_PermissionMapping(t *testing.T) {
	sess, err := testFactory()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(testFactory)
	srv.w = io.Discard
	req := safety.PermissionRequest{
		PermissionRequest: contracts.PermissionRequest{
			ToolName: "Bash", ToolID: "call_9", Summary: "run tests", Identity: "Bash:go test ./...",
		},
		Args: map[string]any{"command": "go test ./..."},
	}
	params := permissionRequestParams("sess_1", req, srv.permissionCall("sess_1", &acpSession{sess: sess}, req))
	if params["sessionId"] != "sess_1" {
		t.Fatalf("sessionId = %v", params["sessionId"])
	}
	tc, _ := params["toolCall"].(map[string]any)
	if tc["toolCallId"] != "call_9" || tc["title"] != "run tests" || tc["kind"] != "execute" || tc["status"] != "pending" {
		t.Fatalf("toolCall = %+v", tc)
	}
	if input, _ := tc["rawInput"].(map[string]any); input["command"] != "go test ./..." {
		t.Fatalf("the request doesn't show the command: %+v", tc)
	}
	opts, _ := params["options"].([]any)
	if len(opts) != 4 {
		t.Fatalf("options = %+v, want allow_once/allow_always/reject_once/reject_always", params["options"])
	}

	cases := []struct {
		name string
		resp rpcMessage
		want bool
	}{
		{"selected allow", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow"}}`)}, true},
		{"selected allow_always", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow_always"}}`)}, true},
		{"selected reject", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject"}}`)}, false},
		{"selected reject_always", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject_always"}}`)}, false},
		{"cancelled", rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"cancelled"}}`)}, false},
		{"rpc error", rpcMessage{Error: &rpcError{Code: -32603, Message: "boom"}}, false},
		{"empty", rpcMessage{}, false},
		{"garbage", rpcMessage{Result: json.RawMessage(`nope`)}, false},
	}
	for _, tc := range cases {
		if got := permissionAllowed(tc.resp); got != tc.want {
			t.Errorf("%s: permissionAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
	// *_always selections must surface the always flag for the
	// session-scoped exact remembered-rule recording in permissionFnFor.
	if a, always := permissionOutcome(rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow_always"}}`)}); !a || !always {
		t.Errorf("allow_always outcome = (%v,%v), want (true,true)", a, always)
	}
	if a, always := permissionOutcome(rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"reject_always"}}`)}); a || !always {
		t.Errorf("reject_always outcome = (%v,%v), want (false,true)", a, always)
	}
	if a, always := permissionOutcome(rpcMessage{Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow"}}`)}); !a || always {
		t.Errorf("allow outcome = (%v,%v), want (true,false)", a, always)
	}
}
