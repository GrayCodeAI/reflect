package session

import (
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// rewindFixture mirrors internal/session's checkpoint fixture shape on
// RawMessages: plain turns, a tool call/result pair between them.
func rewindFixture() []types.RelayMessage {
	return []types.RelayMessage{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "read file.go"},
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "t1", Name: "Read"}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "t1", Content: "package main"}}},
		{Role: "assistant", Content: "here's the file"},
		{Role: "user", Content: "now edit it"},
		{Role: "assistant", Content: "done"},
	}
}

// Boundaries match internal/session.ListCheckpoints: user-without-
// tool-results and assistant-without-tool-use; the tool turn pair
// contributes no checkpoint.
func TestListCheckpointsFromRawMessages(t *testing.T) {
	cps := ListCheckpoints(rewindFixture())
	wantRoles := []string{"user", "assistant", "user", "assistant", "user", "assistant"}
	wantIndex := []int{0, 1, 2, 5, 6, 7}
	if len(cps) != len(wantRoles) {
		t.Fatalf("checkpoints = %+v, want %d", cps, len(wantRoles))
	}
	for i, cp := range cps {
		if cp.Role != wantRoles[i] || cp.Index != wantIndex[i] || cp.Ordinal != i {
			t.Fatalf("checkpoint %d = %+v, want role=%s index=%d ordinal=%d", i, cp, wantRoles[i], wantIndex[i], i)
		}
	}
	if cps[0].Preview != "hello" || cps[3].Preview != "here's the file" {
		t.Fatalf("previews = %q / %q, want hello / here's the file", cps[0].Preview, cps[3].Preview)
	}
	if got := ListCheckpoints(nil); len(got) != 0 {
		t.Fatalf("nil messages checkpoints = %+v, want empty", got)
	}
}

// Assistant text carried only in ContentParts still checkpoints.
func TestListCheckpointsContentPartsPreview(t *testing.T) {
	msgs := []types.RelayMessage{
		{Role: "user", ContentParts: []types.ContentPart{{Type: "text", Text: "part question"}}},
		{Role: "assistant", ContentParts: []types.ContentPart{{Type: "text", Text: "part answer"}}},
	}
	cps := ListCheckpoints(msgs)
	if len(cps) != 2 || cps[0].Preview != "part question" || cps[1].Preview != "part answer" {
		t.Fatalf("checkpoints = %+v, want 2 content-part previews", cps)
	}
}

// Truncating to any checkpoint keeps tool pairs intact: the retained
// prefix validates, ends at the checkpoint, and reports the tail size.
func TestTruncateToCheckpointPreservesToolPairs(t *testing.T) {
	msgs := rewindFixture()
	cps := ListCheckpoints(msgs)
	for _, cp := range cps {
		out, removed, err := TruncateToCheckpoint(msgs, cp)
		if err != nil {
			t.Fatalf("truncate to %+v: %v", cp, err)
		}
		if len(out) != cp.Index+1 {
			t.Fatalf("truncate to %+v kept %d messages, want %d", cp, len(out), cp.Index+1)
		}
		if removed != len(msgs)-(cp.Index+1) {
			t.Fatalf("truncate to %+v removed=%d, want %d", cp, removed, len(msgs)-(cp.Index+1))
		}
		if err := ValidateToolPairs(out); err != nil {
			t.Fatalf("truncate to %+v broke tool pairs: %v (kept %+v)", cp, err, out)
		}
	}
	// Mutating the result must not alias the input.
	out, _, err := TruncateToCheckpoint(msgs, cps[2])
	if err != nil {
		t.Fatal(err)
	}
	out[0].Content = "mutated"
	if msgs[0].Content != "hello" {
		t.Fatal("truncated slice aliases the input messages")
	}
}

// A checkpoint built on a malformed history (dangling tool-use or
// orphan results at the cut) still truncates to a paired prefix.
func TestTruncateToCheckpointDropsDanglingFragment(t *testing.T) {
	msgs := []types.RelayMessage{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "t9", Name: "Bash"}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "missing", Content: "orphan"}}},
	}
	out, removed, err := TruncateToCheckpoint(msgs, Checkpoint{Ordinal: 0, Index: 3, Role: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || removed != 2 {
		t.Fatalf("out=%d removed=%d, want dangling pair dropped to 2/2: %+v", len(out), removed, out)
	}
	if err := ValidateToolPairs(out); err != nil {
		t.Fatalf("sanitized prefix tool pairs: %v", err)
	}
	if _, _, err := TruncateToCheckpoint(msgs, Checkpoint{Index: 99}); err == nil {
		t.Fatal("out-of-range checkpoint index must error")
	}
	if _, _, err := TruncateToCheckpoint(nil, Checkpoint{Index: 0}); err == nil {
		t.Fatal("checkpoint into empty history must error")
	}
}

func TestParseCheckpointArg(t *testing.T) {
	cps := ListCheckpoints(rewindFixture())
	for arg, want := range map[string]int{"0": 0, "3": 3, "#5": 5, " 2 ": 2} {
		cp, err := ParseCheckpointArg(arg, cps)
		if err != nil || cp.Ordinal != want {
			t.Fatalf("ParseCheckpointArg(%q) = %+v, %v; want ordinal %d", arg, cp, err, want)
		}
	}
	for _, arg := range []string{"", "last", "abc", "-1", "6", "99", "1.5"} {
		if cp, err := ParseCheckpointArg(arg, cps); err == nil {
			t.Fatalf("ParseCheckpointArg(%q) = %+v, want error", arg, cp)
		}
	}
	if _, err := ParseCheckpointArg("0", nil); err == nil {
		t.Fatal("empty checkpoint list must error")
	}
}

func TestValidateToolPairs(t *testing.T) {
	if err := ValidateToolPairs(rewindFixture()); err != nil {
		t.Fatalf("fixture should validate: %v", err)
	}
	dangling := []types.RelayMessage{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "t1", Name: "Read"}}},
	}
	if err := ValidateToolPairs(dangling); err == nil {
		t.Fatal("dangling tool call must fail validation")
	}
	orphan := []types.RelayMessage{
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "nope", Content: "x"}}},
	}
	if err := ValidateToolPairs(orphan); err == nil {
		t.Fatal("orphan tool result must fail validation")
	}
}

func TestFormatCheckpointListAndDisplayCount(t *testing.T) {
	cps := ListCheckpoints(rewindFixture())
	out := FormatCheckpointList(cps)
	for _, fragment := range []string{"> [0] user (msg 0): hello", "< [3] assistant (msg 5): here's the file", "> [4] user (msg 6): now edit it", "< [5] assistant (msg 7): done"} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("format %q missing %q", out, fragment)
		}
	}
	if got := FormatCheckpointList(nil); got != "No checkpoints available." {
		t.Fatalf("empty format = %q, want %q", got, "No checkpoints available.")
	}
	// Fixture display entries: 3 plain user + 3 assistant texts after
	// the pair... counted per Hydrate rules: user,assistant,user,
	// (tool-use assistant: content empty + tooluse => only the use),
	// tool-result user, assistant text, user, assistant text = 8.
	if got := DisplayCountForMessages(rewindFixture()); got != 8 {
		t.Fatalf("display count = %d, want 8", got)
	}
}
