// Package engine — headless JSONL event output for CI.
//
// The daemon already streams SSE events over its HTTP API. This file exposes
// the same shaped event on stdout as newline-delimited JSON so that `reflect
// print`/`-p` (and any future `--output-format jsonl` invocation) can feed
// machine-readable transcript lines into CI pipelines, mirroring
// `codex exec --json` / `claude -p --output-format json`.
//
// Each emitted line is a JSON object with a stable envelope:
//
//	{"type":"content","content":"...","turn":3}
//	{"type":"tool_use","tool":"Read","input":{...},"turn":3}
//	{"type":"tool_result","tool":"Read","content":"...","turn":3}
//	{"type":"usage","prompt_tokens":100,"completion_tokens":32,"total_tokens":132,"turn":3}
//	{"type":"done","stop_reason":"end_turn","turn":3}
//	{"type":"error","error":"...","turn":3}
package engine

import (
	"encoding/json"
	"io"
	"sync"
)

// JSONLEventWriter writes typed engine events to an io.Writer as newline-delimited
// JSON. It is concurrency-safe so the agent loop can emit from multiple
// goroutines (e.g. tool-result fan-out) without interleaving lines.
type JSONLEventWriter struct {
	mu  *sync.Mutex
	out io.Writer
	// turn tracks which agent turn the current event belongs to; callers bump
	// it via WithTurn so emitted lines carry a stable turn index.
	turn int
}

// NewJSONLEventWriter wraps w so every WriteEvent call produces one JSON line.
func NewJSONLEventWriter(w io.Writer) *JSONLEventWriter {
	return &JSONLEventWriter{mu: &sync.Mutex{}, out: w}
}

// WithTurn returns a derived writer that stamps emitted lines with the given
// turn index. The receiver is not mutated; the underlying mutex and writer are
// shared so concurrent calls (across derived writers) stay synchronized.
func (j *JSONLEventWriter) WithTurn(turn int) *JSONLEventWriter {
	return &JSONLEventWriter{mu: j.mu, out: j.out, turn: turn}
}

// Event is the typed payload emitted per line. The Type field discriminates the
// shape of Data.
type JSONLEvent struct {
	Type string `json:"type"`
	Turn int    `json:"turn,omitempty"`
	Data any    `json:"data"`
}

// WriteEvent emits one JSON line for evt. It is the single hot path; keep it
// allocation-light (no struct copy of Data — it's an interface value).
func (j *JSONLEventWriter) WriteEvent(evt JSONLEvent) error {
	evt.Turn = j.turn
	line, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	// One write per line; io.Writer.Write is called once so a concurrent
	// reader of the pipe never sees a partial JSON object.
	_, werr := j.out.Write(append(line, '\n'))
	return werr
}

// Emit convenience helpers for the common streams.

func (j *JSONLEventWriter) Content(turn int, s string) error {
	return j.WithTurn(turn).WriteEvent(JSONLEvent{Type: "content", Data: StringPayload{Value: s}})
}

func (j *JSONLEventWriter) Done(turn int, stopReason string) error {
	return j.WithTurn(turn).WriteEvent(JSONLEvent{Type: "done", Data: StringPayload{Value: stopReason}})
}

// Payloads mirror the daemon's SSE envelopes so a single consumer shape works
// for both transport layers.

type StringPayload struct {
	Value string `json:"value"`
}

type ToolResultPayload struct {
	Tool    string `json:"tool"`
	Content string `json:"content"`
}
