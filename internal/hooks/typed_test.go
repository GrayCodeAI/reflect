package hooks

import (
	"context"
	"testing"
)

func TestToolEventFromEnvelopeDecodesPayload(t *testing.T) {
	env := EventEnvelope{
		EventType: EventPostTool,
		Payload: map[string]interface{}{
			"tool":   "Edit",
			"args":   map[string]interface{}{"path": "main.go"},
			"output": "Edited main.go",
			"is_err": true,
		},
	}
	ev := ToolEventFromEnvelope(env)
	if ev.Tool != "Edit" || ev.Output != "Edited main.go" || !ev.IsErr {
		t.Errorf("unexpected decode: %+v", ev)
	}
	if ev.Path != "main.go" {
		t.Errorf("expected path decoded from args, got %q", ev.Path)
	}
	if ev.Args["path"] != "main.go" {
		t.Errorf("args missing: %+v", ev.Args)
	}
	// Empty payload must not panic and yields zero values.
	empty := ToolEventFromEnvelope(EventEnvelope{})
	if empty.Tool != "" || empty.Path != "" {
		t.Errorf("empty envelope should decode to zero ToolEvent, got %+v", empty)
	}
}

func TestOnBeforeToolAndOnAfterToolDispatch(t *testing.T) {
	r := NewRegistry()
	var before, after []ToolEvent
	r.OnBeforeTool("before", 10, func(_ context.Context, ev ToolEvent) error {
		before = append(before, ev)
		return nil
	})
	r.OnAfterTool("after", 10, func(_ context.Context, ev ToolEvent) error {
		after = append(after, ev)
		return nil
	})
	// Nil handlers register nothing (no panic, no dispatch).
	r.OnAfterTool("nil-handler", 1, nil)

	payload := map[string]interface{}{"tool": "Read", "output": "ok"}
	if err := r.Execute(context.Background(), EventPreTool, payload); err != nil {
		t.Fatal(err)
	}
	if err := r.Execute(context.Background(), EventPostTool, payload); err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].Tool != "Read" {
		t.Errorf("before hook not dispatched correctly: %+v", before)
	}
	if len(after) != 1 || after[0].Output != "ok" {
		t.Errorf("after hook not dispatched correctly: %+v", after)
	}
}

func TestOnToolFailureDispatch(t *testing.T) {
	r := NewRegistry()
	var got []ToolEvent
	r.OnToolFailure("on-fail", 5, func(_ context.Context, ev ToolEvent) error {
		got = append(got, ev)
		return nil
	})
	if err := r.Execute(context.Background(), EventPostToolFailure, map[string]interface{}{"tool": "Bash", "is_err": true}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Tool != "Bash" || !got[0].IsErr {
		t.Errorf("failure hook not dispatched correctly: %+v", got)
	}
}
