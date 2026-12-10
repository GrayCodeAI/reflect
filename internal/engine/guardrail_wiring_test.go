package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/guardrail"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// Tool-scope guardrail trips before execution: the tool never runs and
// the result carries the typed TripwireError.
func TestGuardrailToolScopeBlocksExecution(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.RegisterGuardrail(guardrail.GuardrailFunc{
		GuardrailName:  "no-reads",
		GuardrailScope: guardrail.ScopeTool,
		Fn: func(_ context.Context, ev guardrail.Event) error {
			return guardrail.Trip("no-reads", guardrail.ScopeTool, "reads disabled by test guardrail")
		},
	})
	ch := make(chan StreamEvent, 8)
	results := sess.Tools().ExecuteAll(context.Background(),
		[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
	if len(results) != 1 || !results[0].isErr {
		t.Fatalf("tool-scope trip did not fail the call: %#v", results)
	}
	if !guardrail.IsTripwire(results[0].err) {
		t.Fatalf("tool trip err = %v, want TripwireError", results[0].err)
	}
	if strings.Contains(results[0].output, "result-7") {
		t.Fatal("tool executed despite guardrail trip")
	}
}

// Output-scope guardrail trips after execution: the raw result never
// reaches the model; the call fails with the typed trip error.
func TestGuardrailOutputScopeBlocksResult(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.RegisterGuardrail(guardrail.GuardrailFunc{
		GuardrailName:  "no-result-7",
		GuardrailScope: guardrail.ScopeOutput,
		Fn: func(_ context.Context, ev guardrail.Event) error {
			if strings.Contains(ev.Output, "result-7") {
				return guardrail.Trip("no-result-7", guardrail.ScopeOutput, "forbidden result")
			}
			return nil
		},
	})
	ch := make(chan StreamEvent, 8)
	results := sess.Tools().ExecuteAll(context.Background(),
		[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
	if len(results) != 1 || !results[0].isErr {
		t.Fatalf("output-scope trip did not fail the call: %#v", results)
	}
	if !guardrail.IsTripwire(results[0].err) {
		t.Fatalf("output trip err = %v, want TripwireError", results[0].err)
	}
}

// Input-scope guardrail trips before any model call and aborts the turn
// with an error event.
func TestGuardrailInputScopeBlocksPrompt(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	client := &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{{Type: "content", Content: "should not happen"}, {Type: "done", StopReason: "end_turn"}},
	}}
	sess := NewSessionWithClient(client, "test", "test-model", "test system", tool.NewRegistry(orderedReadTool{}), false)
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.RegisterGuardrail(guardrail.GuardrailFunc{
		GuardrailName:  "no-forbidden-input",
		GuardrailScope: guardrail.ScopeInput,
		Fn: func(_ context.Context, ev guardrail.Event) error {
			if strings.Contains(ev.Prompt, "forbidden") {
				return guardrail.Trip("no-forbidden-input", guardrail.ScopeInput, "forbidden prompt")
			}
			return nil
		},
	})
	sess.AddUser("please do the forbidden thing")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := sess.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sawTrip := false
	for event := range stream {
		if event.Type == "error" && strings.Contains(event.Content, "tripped") {
			sawTrip = true
		}
		if event.Type == "content" && strings.Contains(event.Content, "should not happen") {
			t.Fatal("model was called despite input guardrail trip")
		}
	}
	if !sawTrip {
		t.Fatal("no guardrail trip error event emitted")
	}
}

// With no guardrails registered the chain is a pass-through: the same
// call executes normally.
func TestGuardrailEmptyChainPassesThrough(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	ch := make(chan StreamEvent, 8)
	results := sess.Tools().ExecuteAll(context.Background(),
		[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
	if len(results) != 1 || results[0].isErr || !strings.Contains(results[0].output, "result-7") {
		t.Fatalf("empty-chain call did not execute normally: %#v", results)
	}
}
