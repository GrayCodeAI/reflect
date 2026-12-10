package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

// ndjsonSchemaVersion is documented in docs/plans/top20-p2-extras.md (G38).
// The contract is additive: fields may be added, types are stable.
//
// Every line is one JSON object: {"type", "seq", "time", "session_id", ...}
//   session_start  model
//   message_delta  content            (per streamed content chunk)
//   thinking       content            (per thinking chunk)
//   tool_start     tool, tool_id
//   tool_end       tool, tool_id, content (tool output)
//   usage          usage{prompt_tokens,completion_tokens,cache_read_tokens,cache_write_tokens,provider,model}
//   message_final  content            (full accumulated response)
//   error          error
//   done           result{...ExecResult...}  (always the last line)

// ndjsonEvent is the wire shape of one NDJSON line.
type ndjsonEvent struct {
	Type      string              `json:"type"`
	Seq       int                 `json:"seq"`
	Time      string              `json:"time"`
	SessionID string              `json:"session_id,omitempty"`
	Model     string              `json:"model,omitempty"`
	Content   string              `json:"content,omitempty"`
	Tool      string              `json:"tool,omitempty"`
	ToolID    string              `json:"tool_id,omitempty"`
	Usage     *engine.StreamUsage `json:"usage,omitempty"`
	Error     string              `json:"error,omitempty"`
	Result    *ExecResult         `json:"result,omitempty"`
}

// ndjsonEmitter writes the G38 NDJSON contract to w, one object per line.
type ndjsonEmitter struct {
	enc       *json.Encoder
	seq       int
	sessionID string
	model     string
}

func newNDJSONEmitter(w io.Writer, sessionID, model string) *ndjsonEmitter {
	return &ndjsonEmitter{enc: json.NewEncoder(w), sessionID: sessionID, model: model}
}

func (e *ndjsonEmitter) emit(ev ndjsonEvent) {
	e.seq++
	ev.Seq = e.seq
	ev.Time = time.Now().UTC().Format(time.RFC3339Nano)
	if ev.SessionID == "" {
		ev.SessionID = e.sessionID
	}
	_ = e.enc.Encode(ev)
}

// start emits the session_start line.
func (e *ndjsonEmitter) start() {
	e.emit(ndjsonEvent{Type: "session_start", Model: e.model})
}

// emitStreamEvent maps one engine stream event onto the NDJSON contract.
// It reports whether the event produced a line ("done" is emitted by
// finish, after totals are known, so it is skipped here).
func (e *ndjsonEmitter) emitStreamEvent(ev engine.StreamEvent) bool {
	switch ev.Type {
	case "content":
		e.emit(ndjsonEvent{Type: "message_delta", Content: ev.Content})
	case "thinking":
		e.emit(ndjsonEvent{Type: "thinking", Content: ev.Content})
	case "tool_use":
		e.emit(ndjsonEvent{Type: "tool_start", Tool: ev.ToolName, ToolID: ev.ToolID})
	case "tool_result":
		e.emit(ndjsonEvent{Type: "tool_end", Tool: ev.ToolName, ToolID: ev.ToolID, Content: ev.Content})
	case "usage":
		e.emit(ndjsonEvent{Type: "usage", Usage: ev.Usage})
	case "error":
		e.emit(ndjsonEvent{Type: "error", Error: ev.Content})
	case "done":
		// Emitted by finish() with the final result totals.
		return false
	default:
		return false
	}
	return true
}

// finish emits message_final then done (always the last line).
func (e *ndjsonEmitter) finish(result ExecResult, response string) {
	e.emit(ndjsonEvent{Type: "message_final", Content: response})
	res := result
	e.emit(ndjsonEvent{Type: "done", Result: &res})
}

// validateExecOutput validates the --output/--output-format value and its
// combination with other exec modes.
func validateExecOutput(format string, fanout int) error {
	switch format {
	case "text", "json", "stream-json", "ndjson":
	default:
		return fmt.Errorf("--output-format must be one of: text, json, stream-json, ndjson")
	}
	if format == "ndjson" && fanout > 1 {
		return fmt.Errorf("--output ndjson is not supported with --fanout (fan-out prints its own comparison report)")
	}
	return nil
}
