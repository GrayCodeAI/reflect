package eventlog

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProjectTurnOutline_TurnsAndStats(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	events := []Event{
		{Type: TurnStart, Seq: 1, At: t0, Data: BoundaryFact{Turn: 1}},
		{Type: UserMessage, Seq: 2, At: t0.Add(10 * time.Millisecond), Data: Message{Role: "user", Content: "   Analyze   \n  " + strings.Repeat("word ", 20)}},
		{Type: StepStart, Seq: 3, At: t0.Add(20 * time.Millisecond), Data: BoundaryFact{Turn: 1, Step: 1}},
		{Type: ToolCall, Seq: 4, At: t0.Add(30 * time.Millisecond)},
		{Type: CompactionEnd, Seq: 5, At: t0.Add(40 * time.Millisecond)},
		{Type: AssistantMsg, Seq: 6, At: t0.Add(50 * time.Millisecond), Data: Message{Role: "assistant", Content: "Final summary response."}},
		{Type: TurnEnd, Seq: 7, At: t0.Add(1500 * time.Millisecond), Data: BoundaryFact{Turn: 1}},
	}

	out := ProjectTurnOutline(events)
	if out.Stats.Turns != 1 || out.Stats.Steps != 1 || out.Stats.ToolCalls != 1 || out.Stats.Compactions != 1 {
		t.Fatalf("unexpected stats: %+v", out.Stats)
	}
	if len(out.Turns) != 1 {
		t.Fatalf("expected 1 turn, got %d", len(out.Turns))
	}
	entry := out.Turns[0]
	if entry.Seq != 1 || entry.Response != "Final summary response." || entry.ToolCalls != 1 {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	if utf8.RuneCountInString(entry.Prompt) > turnOutlinePromptLimit || !strings.HasSuffix(entry.Prompt, "…") {
		t.Fatalf("expected clipped prompt <= %d runes with ellipsis, got %q", turnOutlinePromptLimit, entry.Prompt)
	}
	if out.Stats.TotalDurationMs != 1500 {
		t.Fatalf("expected TotalDurationMs=1500, got %d", out.Stats.TotalDurationMs)
	}
}
