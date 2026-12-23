package stats

import (
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

// The report used to read a file that nothing wrote.
func TestCollectReadsSessionsAndLedger(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if r, err := Collect(30); err != nil || !r.Empty() {
		t.Fatalf("without data: %+v, %v", r, err)
	}

	for id, tools := range map[string][]string{"one": {"Read", "Edit", "Read"}, "two": {"Bash"}} {
		s := &session.Session{ID: id, Model: "known", Messages: []session.Message{{Role: "user", Content: "hi"}}}
		for _, name := range tools {
			s.Messages = append(s.Messages, session.Message{Role: "assistant", ToolUse: []session.ToolCall{{ID: name, Name: name}}})
		}
		if err := session.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for _, r := range []usage.Record{
		{Model: "known", TotalCost: 0.25, CreatedAtMS: now.UnixMilli()},
		{Model: "known", TotalCost: 0.25, CreatedAtMS: now.UnixMilli()},
		{Model: "local", Unpriced: true, CreatedAtMS: now.AddDate(0, 0, -2).UnixMilli()},
		{Model: "known", TotalCost: 9, CreatedAtMS: now.AddDate(0, 0, -40).UnixMilli()}, // too old
	} {
		if err := usage.Append(r); err != nil {
			t.Fatal(err)
		}
	}

	r, err := Collect(30)
	if err != nil {
		t.Fatal(err)
	}
	if r.TotalSessions != 2 || r.TotalMessages != 6 || r.TotalToolCalls != 4 || r.ActiveDays != 2 {
		t.Errorf("sessions: %+v", r)
	}
	if r.TotalCostUSD != 0.5 || !r.Unpriced || r.AvgCostPerSession != 0.25 {
		t.Errorf("costs: %+v", r)
	}
	if got := r.Models["known"]; got != (Model{Requests: 2, Messages: 6, CostUSD: 0.5}) {
		t.Errorf("known model: %+v", got)
	}
	if got := r.Models["local"]; got != (Model{Requests: 1, Unpriced: true}) {
		t.Errorf("model without a price: %+v", got)
	}
	if len(r.TopTools) != 3 || r.TopTools[0] != (Tool{"Read", 2}) || r.TopTools[1].Name != "Bash" {
		t.Errorf("tools: %+v", r.TopTools)
	}
	if n := len(r.DailyBreakdown); n != 2 || r.DailyBreakdown[1] != (Day{now.Format(time.DateOnly), 2, 0.5}) {
		t.Errorf("days: %+v", r.DailyBreakdown)
	}
}
