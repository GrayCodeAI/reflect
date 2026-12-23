package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type countedTool struct{ runs *int }

func (countedTool) Name() string               { return "Read" }
func (countedTool) Description() string        { return "reads a file" }
func (countedTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (t countedTool) Execute(context.Context, json.RawMessage) (string, error) {
	*t.runs++
	return "", nil
}

// A call whose arguments were cut off would run with the tool's defaults.
func TestCallWithBrokenArgumentsIsNotRun(t *testing.T) {
	runs := 0
	sess := NewSession("", "", "", tool.NewRegistry(countedTool{&runs}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	for args, run := range map[string]bool{`{"path": "/tmp/x`: false, `["a"]`: false, "": true} {
		call := types.ToolCall{ID: "c1", Name: "Read", Arguments: map[string]any{"_raw": args}}
		if run {
			call.Arguments = map[string]any{}
		}
		runs = 0
		got := sess.Tools().ExecuteOne(t.Context(), call, nil, make(chan StreamEvent, 8), 0, "")
		if (runs == 1) != run || got.isErr == run {
			t.Fatalf("arguments %q: ran %d times, result %q", args, runs, got.output)
		}
		if !run && (!strings.Contains(got.output, "Read was not run") || !strings.Contains(got.output, "JSON")) {
			t.Fatalf("the model is told %q", got.output)
		}
	}
}
