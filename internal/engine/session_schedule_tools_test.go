package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/schedule"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestTurnScheduleToolsUseOwnerJournal(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	registry := tool.NewRegistry(tool.ScheduleCreateTool{}, tool.ScheduleListTool{}, tool.ScheduleDeleteTool{})
	newSession := func() *Session {
		s := NewSessionWithClient(NewMockClientForTest(), "test", "fixture", "", registry, false)
		s.PermSvc().SetAutonomy(safety.AutonomyYOLO) // allow-all mode; this test is about journal scoping, not permissions
		s.SetWorkingDir(t.TempDir())
		s.ResumeTurnSchedules()
		return s
	}
	run := func(s *Session, name, args string) string {
		t.Helper()
		var input map[string]any
		if err := json.Unmarshal([]byte(args), &input); err != nil {
			t.Fatal(err)
		}
		output, failed := s.Tools().ExecuteRegistered(t.Context(), types.ToolCall{ID: "schedule-call", Name: name, Arguments: input}, make(chan StreamEvent, 32))
		if failed {
			t.Fatal(name, output)
		}
		return output
	}
	a, b := newSession(), newSession()
	run(a, "ScheduleCreate", `{"prompt":"do this only in session A","duration":"2h"}`)
	items := schedule.Fold(a.Journal().Snapshot())
	if len(items) != 1 || len(schedule.Fold(b.Journal().Snapshot())) != 0 {
		t.Fatal("schedule creation was not scoped to session A")
	}
	if got := run(b, "ScheduleList", "{}"); strings.Contains(got, "session A") {
		t.Fatal("foreign reminder visible to model", got)
	}
	for id := range items {
		a.Journal().AppendScheduleUpdate(eventlog.ScheduleUpdateFact{ID: id, Prompt: new("edited in the browser")})
		if got := run(a, "ScheduleList", "{}"); !strings.Contains(got, "edited in the browser") {
			t.Fatal(got)
		}
		run(a, "ScheduleDelete", `{"id":"`+id+`"}`)
	}
	if len(schedule.Fold(a.Journal().Snapshot())) != 0 {
		t.Fatal("tool deletion did not update journal")
	}
}
