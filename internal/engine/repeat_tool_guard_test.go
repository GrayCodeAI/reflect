package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestValidateRepeatToolConfig_FailLoud(t *testing.T) {
	cases := []RepeatToolReminderConfig{
		{Thresholds: []int{}},
		{Thresholds: []int{1, 3}},
		{Thresholds: []int{3, 3}},
		{Thresholds: []int{3}, ArgumentsPreviewChars: -1},
	}
	for i, c := range cases {
		if _, err := NewRepeatToolGuard(c); err == nil {
			t.Fatalf("case %d: expected validation error, got nil", i)
		}
	}
}

func TestRepeatToolGuard_ThresholdsAndReset(t *testing.T) {
	g := MustNewRepeatToolGuard(RepeatToolReminderConfig{
		Thresholds:            []int{3, 5},
		RestartCountAfter:     []string{"Wait*"},
		ArgumentsPreviewChars: 24,
	})
	p := tool.NewPipeline()
	p.Register(tool.StagePostExecute, g.Interceptor())

	run := func(name string, args map[string]any, isErr bool) string {
		res := &tool.ToolResult{
			Request: tool.ToolRequest{Call: types.ToolCall{Name: name, Arguments: args}},
			Output:  "base",
			IsError: isErr,
		}
		if err := p.Run(tool.StagePostExecute, context.Background(), res.Request, res); err != nil {
			t.Fatalf("pipeline Run error: %v", err)
		}
		return res.Output
	}

	// Same logical args in different key order count together.
	a1 := map[string]any{"b": 2, "a": "alpha-value-long-argument"}
	a2 := map[string]any{"a": "alpha-value-long-argument", "b": 2}

	if out := run("Read", a1, false); out != "base" {
		t.Fatalf("call 1 unexpectedly reminded: %q", out)
	}
	if out := run("Read", a2, false); out != "base" {
		t.Fatalf("call 2 unexpectedly reminded: %q", out)
	}
	// Call 3: gentle reminder
	out3 := run("Read", a1, false)
	if !strings.Contains(out3, gentleRepeatReminder) {
		t.Fatalf("call 3 missing gentle reminder: %q", out3)
	}
	// Call 4: between thresholds, silent
	if out := run("Read", a1, true); out != "base" {
		t.Fatalf("call 4 unexpectedly reminded: %q", out)
	}
	// Call 5 (even errored calls advance chain): detailed reminder + capped preview
	out5 := run("Read", a2, true)
	if !strings.Contains(out5, "consecutive_calls: 5") || !strings.Contains(out5, "more chars)") {
		t.Fatalf("call 5 missing detailed truncated reminder: %q", out5)
	}

	// Successful RestartCountAfter pattern clears the chain; errored one does not.
	_ = run("WaitTasks", map[string]any{}, true)
	if out := run("WaitTasks", map[string]any{}, false); out != "base" {
		t.Fatalf("restart call unexpectedly reminded: %q", out)
	}
	if out := run("Read", a1, false); out != "base" {
		t.Fatalf("chain did not reset after successful RestartCountAfter: %q", out)
	}

	// Reset() clears the chain on user interjection.
	_ = run("Read", a1, false) // count=2
	g.Reset()
	if out := run("Read", a1, false); out != "base" {
		t.Fatalf("chain did not reset on Reset(): %q", out)
	}
}

func TestRepeatToolGuard_IncludeExcludeWildcards(t *testing.T) {
	g := MustNewRepeatToolGuard(RepeatToolReminderConfig{
		Thresholds: []int{2},
		Include:    []string{"mcp_*", "Read"},
		Exclude:    []string{"mcp_noisy"},
	})
	p := tool.NewPipeline()
	p.Register(tool.StagePostExecute, g.Interceptor())

	run := func(name string) string {
		res := &tool.ToolResult{
			Request: tool.ToolRequest{Call: types.ToolCall{Name: name, Arguments: map[string]any{"x": 1}}},
			Output:  "ok",
		}
		_ = p.Run(tool.StagePostExecute, context.Background(), res.Request, res)
		return res.Output
	}

	// Excluded tool is completely transparent: neither triggers nor breaks Read chain.
	if out := run("Read"); out != "ok" {
		t.Fatalf("unexpected reminder on call 1: %q", out)
	}
	if out := run("mcp_noisy"); out != "ok" {
		t.Fatalf("excluded tool should stay silent: %q", out)
	}
	if out := run("mcp_noisy"); out != "ok" {
		t.Fatalf("excluded tool should never count: %q", out)
	}
	if out := run("Bash"); out != "ok" {
		t.Fatalf("unincluded tool should stay transparent: %q", out)
	}
	// Call 2 of Read after transparent excluded/unincluded calls still triggers count=2!
	if out := run("Read"); !strings.Contains(out, gentleRepeatReminder) {
		t.Fatalf("transparent calls broke chain: %q", out)
	}
}
