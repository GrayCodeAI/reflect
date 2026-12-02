package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func readBrowserRuns(t *testing.T, s *Server, id string) []*activityWorkflow {
	t.Helper()
	response := browserRequest(s, "GET", "/web/sessions/"+id+"/activity", s.apiKey, "", "")
	var activity struct {
		Workflows []*activityWorkflow `json:"workflows"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &activity) != nil {
		t.Fatalf("read workflow history: %d %s", response.Code, response.Body)
	}
	if strings.Contains(response.Body.String(), "private-input") {
		t.Fatalf("activity leaked tool arguments or raw output: %s", response.Body)
	}
	return activity.Workflows
}

func TestBrowserWorkflowLiveRefreshAndColdReplay(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	registry := tool.NewRegistry(tool.AskUserQuestionTool{})
	server := func() *Server {
		return New(Config{APIKey: "private", BrowserPairingCode: "pair"}, func(ChatRequest) (*engine.Session, error) {
			c := &browserQuestionClient{ChatClient: engine.NewMockClientForTest()}
			return engine.NewSessionWithClient(c, "test", "test", "", registry, false), nil
		})
	}
	s := server()
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	for _, id := range []string{"flow-session", "other-session"} {
		if err := session.Save(&session.Session{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"session_id":"flow-session","prompt":"Ask before choosing a project color."}`))
	r.Header.Set("Authorization", "Bearer "+s.apiKey)
	r.Header.Set("X-Reflect-Interactive", "1")
	r.Header.Set("Accept", "text/event-stream")
	refreshed := false
	w := &respondingBrowser{ResponseRecorder: httptest.NewRecorder(), onPrompt: func(p browserPrompt) {
		runs := readBrowserRuns(t, s, "flow-session")
		if len(runs) != 1 || runs[0].Status != "in_progress" || len(runs[0].Steps) != 1 || runs[0].Steps[0].Name != "AskUserQuestion" {
			t.Fatalf("missing active tool run: %+v", runs)
		}
		if foreign := readBrowserRuns(t, s, "other-session"); len(foreign) != 0 {
			t.Fatal("workflow history crossed sessions")
		}
		if p.SessionID != "flow-session" {
			t.Fatal("misrouted prompt")
		}
		body := `{"allow":true}`
		if p.Question != nil {
			body = `{"selected":[1]}`
			refreshed = true
		}
		result := browserRequest(s, "POST", "/web/sessions/flow-session/interactions/"+p.ID, s.apiKey, testWebOrigin, body)
		if result.Code != 204 {
			t.Fatal(result.Code, result.Body)
		}
	}}
	s.server.Handler.ServeHTTP(w, r)
	if w.Code != 200 || !refreshed || !strings.Contains(w.Body.String(), "event: done") {
		t.Fatal(w.Code, w.Body)
	}
	_ = s.Stop(context.Background())
	s = server()
	runs := readBrowserRuns(t, s, "flow-session")
	if len(runs) != 1 || runs[0].Status != "completed" || runs[0].Turn < 1 || runs[0].StartedAt == nil || len(runs[0].Steps) != 1 || runs[0].Steps[0].Status != "completed" {
		t.Fatalf("cold history missing or duplicated a tool step: %+v", runs)
	}
	if resp := browserRequest(s, "GET", "/web/sessions/flow-session/activity", "", "", ""); resp.Code != 401 {
		t.Fatalf("unpaired request returned %d", resp.Code)
	}
}

func TestBrowserWorkflowLegacyDefinitionsAndIncompleteHistory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0o700); err != nil {
		t.Fatal(err)
	}
	definition := "name: test-flow\nsteps:\n  - name: '<b>Check</b>'\n    prompt: private-input\n    tool: Read\n"
	if err := os.WriteFile(filepath.Join(dir, "workflows", "fixture.yml"), []byte(definition), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := (tool.WorkflowTool{}).Execute(t.Context(), json.RawMessage(`{"workflow":"fixture"}`))
	if err != nil {
		t.Fatal(err)
	}
	msgs := []types.RelayMessage{
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "old", Name: "Workflow", Arguments: map[string]any{"workflow": "fixture", "args": "private-input"}}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "old", Content: plan}}},
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "again", Name: "Read", Arguments: map[string]any{"path": "private-input"}}, {ID: "missing", Name: "Read"}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "again", Content: "private-input", IsError: true}}},
	}
	if err := session.Save(&session.Session{ID: "legacy-history", Messages: session.FromRuntimeMessages(msgs)}); err != nil {
		t.Fatal(err)
	}
	s := New(Config{APIKey: "private", BrowserPairingCode: "pair"}, nil)
	defer s.Stop(context.Background())
	runs := readBrowserRuns(t, s, "legacy-history")
	if len(runs) != 2 || runs[0].Status != "incomplete" || runs[0].StartedAt != nil || len(runs[0].Steps) != 2 || runs[0].Steps[0].Status != "failed" || runs[0].Steps[1].Status != "incomplete" {
		t.Fatal("legacy terminal or unmatched calls were misclassified", runs)
	}
	for _, invalid := range []any{"unknown", liveActivityJournal{}} {
		s.browserJournals.Store("legacy-history", invalid)
		if fallback := readBrowserRuns(t, s, "legacy-history"); len(fallback) != 2 || fallback[0].Status != "incomplete" {
			t.Fatal("invalid live journal blocked saved history")
		}
	}
	step := runs[1].Steps[0]
	if step.Status != "completed" || step.Workflow != "test-flow" || len(step.Definition) != 1 || step.Definition[0].Name != "<b>Check</b>" || step.Definition[0].Tool != "Read" {
		t.Fatalf("legacy definition: %+v", step)
	}
}

func TestBrowserWorkflowTypedBoundariesAndForeignResults(t *testing.T) {
	j := eventlog.New(nil)
	j.AppendTurnStart(7)
	j.Append(eventlog.ToolWorkflowStart, eventlog.ToolWorkflowBounds{Tool: "Read", CallID: "one", Turn: 7})
	j.Append(eventlog.ToolWorkflowStart, eventlog.ToolWorkflowBounds{Tool: "Write", CallID: "two", Turn: 7})
	j.Append(eventlog.ToolWorkflowEnd, eventlog.ToolWorkflowBounds{Tool: "Write", CallID: "two", Status: "cancelled"})
	j.Append(eventlog.ToolWorkflowEnd, eventlog.ToolWorkflowBounds{Tool: "Read", CallID: "one", Status: "timed_out"})
	j.AppendToolWorkflowAgentStart("explore")
	j.AppendToolWorkflowAgentEnd("explore")
	j.AppendTurnStart(8)
	j.Append(eventlog.ToolResult, eventlog.ToolResultPayload{ToolUseID: "two", IsError: false, Content: "private-input"})
	j.AppendToolWorkflowStart("old-tool")
	j.AppendToolWorkflowEnd("old-tool")
	wire, err := eventlog.MarshalWire(j.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	events, err := eventlog.DecodeWire(wire)
	if err != nil {
		t.Fatal(err)
	}
	runs := projectWorkflowHistory(events, nil)
	if len(runs) != 2 || runs[0].Steps[0].Status != "ended" || len(runs[1].Steps) != 3 || runs[1].Steps[0].Status != "timed_out" || runs[1].Steps[1].Status != "cancelled" || runs[1].Steps[2].Status != "ended" {
		t.Fatalf("workflow boundary pairing: %+v", runs)
	}
}
