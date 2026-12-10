package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

func TestNDJSONEmitterContract(t *testing.T) {
	var buf bytes.Buffer
	e := newNDJSONEmitter(&buf, "sess-1", "test-model")
	e.start()
	for _, ev := range []engine.StreamEvent{
		{Type: "content", Content: "Hel"},
		{Type: "content", Content: "lo"},
		{Type: "tool_use", ToolName: "Bash", ToolID: "t1"},
		{Type: "tool_result", ToolName: "Bash", ToolID: "t1", Content: "done output"},
		{Type: "usage", Usage: &engine.StreamUsage{PromptTokens: 10, CompletionTokens: 5}},
		{Type: "done"}, // must be skipped; finish() emits the real done
		{Type: "something_unknown", Content: "ignored"},
	} {
		e.emitStreamEvent(ev)
	}
	e.finish(ExecResult{SessionID: "sess-1", Response: "Hello", ExitCode: 0, TokensIn: 10, TokensOut: 5, Model: "test-model"}, "Hello")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	wantTypes := []string{"session_start", "message_delta", "message_delta", "tool_start", "tool_end", "usage", "message_final", "done"}
	if len(lines) != len(wantTypes) {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(wantTypes), buf.String())
	}
	for i, line := range lines {
		var ev ndjsonEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("line %d is not one JSON object: %v (%s)", i+1, err, line)
		}
		if ev.Type != wantTypes[i] {
			t.Errorf("line %d: type %q, want %q", i+1, ev.Type, wantTypes[i])
		}
		if ev.Seq != i+1 {
			t.Errorf("line %d: seq %d, want %d (monotonic from 1)", i+1, ev.Seq, i+1)
		}
		if ev.SessionID != "sess-1" {
			t.Errorf("line %d: session_id %q, want sess-1", i+1, ev.SessionID)
		}
		if ev.Time == "" {
			t.Errorf("line %d: missing time", i+1)
		}
		switch ev.Type {
		case "session_start":
			if ev.Model != "test-model" {
				t.Errorf("session_start model = %q", ev.Model)
			}
		case "tool_start":
			if ev.Tool != "Bash" || ev.ToolID != "t1" {
				t.Errorf("tool_start = %q/%q", ev.Tool, ev.ToolID)
			}
		case "usage":
			if ev.Usage == nil || ev.Usage.PromptTokens != 10 || ev.Usage.CompletionTokens != 5 {
				t.Errorf("usage = %+v", ev.Usage)
			}
		case "message_final":
			if ev.Content != "Hello" {
				t.Errorf("message_final content = %q", ev.Content)
			}
		case "done":
			if ev.Result == nil || ev.Result.Response != "Hello" || ev.Result.TokensIn != 10 || ev.Result.ExitCode != 0 {
				t.Errorf("done result = %+v", ev.Result)
			}
		}
	}
}

func TestNDJSONEmitterErrorEvent(t *testing.T) {
	var buf bytes.Buffer
	e := newNDJSONEmitter(&buf, "s", "m")
	e.start()
	if !e.emitStreamEvent(engine.StreamEvent{Type: "error", Content: "boom"}) {
		t.Fatal("error events must emit a line")
	}
	var ev ndjsonEvent
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()[strings.Index(buf.String(), "\n")+1:]), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "error" || ev.Error != "boom" {
		t.Errorf("got %+v", ev)
	}
}

func TestValidateExecOutput(t *testing.T) {
	for _, format := range []string{"text", "json", "stream-json", "ndjson"} {
		if err := validateExecOutput(format, 0); err != nil {
			t.Errorf("format %q must be valid: %v", format, err)
		}
	}
	if err := validateExecOutput("yaml", 0); err == nil {
		t.Error("unknown format must be rejected")
	}
	if err := validateExecOutput("ndjson", 3); err == nil {
		t.Error("ndjson with --fanout must be rejected")
	}
	if err := validateExecOutput("json", 3); err != nil {
		t.Errorf("json with --fanout is allowed: %v", err)
	}
}
