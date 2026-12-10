package atif

import (
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func fixtureMessages() []types.RelayMessage {
	return []types.RelayMessage{
		{Role: "system", Content: "You are an evaluation agent."},
		{Role: "user", Content: "Fix NormalizeLabel in label.go."},
		{Role: "assistant", Content: "I'll read the file.", ToolUse: []types.ToolCall{
			{ID: "read-label", Name: "read_file", Arguments: map[string]any{"path": "label.go"}},
		}},
		{Role: "user", ToolResults: []types.ToolResult{
			{ToolUseID: "read-label", Content: "package main\n"},
		}},
		{Role: "assistant", Content: "Done.", Thinking: "Trim and lowercase."},
	}
}

func fixtureTrajectory(t *testing.T) Trajectory {
	t.Helper()
	cost := 0.001
	prompt, completion := 120, 30
	traj, err := FromMessages(fixtureMessages(), ConvertOptions{
		SessionID: "sess-1", AgentVersion: "1.1.0", ModelName: "test-model",
		PromptTokens: &prompt, CompletionTokens: &completion, CostUSD: &cost,
	})
	if err != nil {
		t.Fatal(err)
	}
	return traj
}

func TestExportPinsATIFv18AndValidates(t *testing.T) {
	traj := fixtureTrajectory(t)
	if traj.SchemaVersion != PinnedVersion || PinnedVersion != "ATIF-v1.8" {
		t.Fatalf("schema_version = %q, want pinned %q", traj.SchemaVersion, PinnedVersion)
	}
	if err := Validate(traj); err != nil {
		t.Fatalf("exported trajectory must validate: %v", err)
	}
	data, err := Marshal(traj)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"schema_version": "ATIF-v1.8"`) {
		t.Fatalf("marshaled output missing pinned version:\n%s", data)
	}
	// Tool result of step 3 is attached as that step's observation.
	if traj.Steps[2].Observation == nil || len(traj.Steps[2].Observation.Results) != 1 ||
		traj.Steps[2].Observation.Results[0].SourceCallID != "read-label" {
		t.Fatalf("observation not attached to tool-call step: %+v", traj.Steps[2])
	}
	if len(traj.Steps) != 4 {
		t.Fatalf("steps = %d, want 4 (tool-result message folds into step 3)", len(traj.Steps))
	}
	for i, st := range traj.Steps {
		if st.StepID != i+1 {
			t.Fatalf("step %d StepID=%d, want sequential", i, st.StepID)
		}
	}
}

func TestValidatorRejectsDriftAndShapeErrors(t *testing.T) {
	base := fixtureTrajectory(t)

	bad := base
	bad.SchemaVersion = "ATIF-v1.9"
	if err := Validate(bad); err == nil || !strings.Contains(err.Error(), "ATIF-v1.8") {
		t.Fatalf("v1.9 must be rejected naming the pin, got %v", err)
	}

	bad = fixtureTrajectory(t)
	bad.Steps[1].StepID = 7
	if err := Validate(bad); err == nil || !strings.Contains(err.Error(), "sequential") {
		t.Fatalf("non-sequential IDs must fail, got %v", err)
	}

	bad = fixtureTrajectory(t)
	bad.Steps[2].Observation.Results[0].SourceCallID = "no-such-call"
	if err := Validate(bad); err == nil || !strings.Contains(err.Error(), "no-such-call") {
		t.Fatalf("dangling observation ref must fail, got %v", err)
	}

	bad = fixtureTrajectory(t)
	bad.Steps[0].ToolCalls = []ToolCall{{ToolCallID: "x", FunctionName: "read_file", Arguments: map[string]any{}}}
	if err := Validate(bad); err == nil {
		t.Fatal("tool_calls on a system step must fail")
	}

	bad = fixtureTrajectory(t)
	bad.Agent.Name = ""
	if err := Validate(bad); err == nil {
		t.Fatal("missing agent.name must fail")
	}
}

func TestRoundTripThroughMessages(t *testing.T) {
	traj := fixtureTrajectory(t)
	msgs, err := ToMessages(traj)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 5 {
		t.Fatalf("round-trip messages = %d, want 5: %+v", len(msgs), msgs)
	}
	if msgs[2].Role != "assistant" || len(msgs[2].ToolUse) != 1 || msgs[2].ToolUse[0].Name != "read_file" {
		t.Fatalf("tool call lost in round-trip: %+v", msgs[2])
	}
	if msgs[3].Role != "user" || len(msgs[3].ToolResults) != 1 || msgs[3].ToolResults[0].ToolUseID != "read-label" {
		t.Fatalf("tool result lost in round-trip: %+v", msgs[3])
	}
	if msgs[4].Thinking != "Trim and lowercase." {
		t.Fatalf("reasoning lost: %+v", msgs[4])
	}
}

func TestParseValidates(t *testing.T) {
	data, err := Marshal(fixtureTrajectory(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(data); err != nil {
		t.Fatalf("Parse(Marshal(export)) must succeed: %v", err)
	}
	if _, err := Parse([]byte(`{"schema_version":"ATIF-v9.9"}`)); err == nil {
		t.Fatal("Parse must reject invalid documents")
	}
}
