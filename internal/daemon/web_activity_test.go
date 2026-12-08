package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/types"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/jobs"
	"github.com/GrayCodeAI/reflect/internal/schedule"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestBrowserActivityFoldsSavedEventsAndScopesJobs(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	log := eventlog.New(nil)
	board, err := tool.SessionTaskBoard(log)
	if err != nil {
		t.Fatal(err)
	}
	board.Create("Shared task", "private description", "", map[string]any{"checkpoint": "private metadata"})
	log.AppendGoalChange("retired", true)
	log.AppendGoalChange("retired", false)
	log.AppendGoalChange("review the changes", true)
	log.AppendScheduleCreate(eventlog.ScheduleCreateFact{ID: "r", Prompt: "final review", DueAt: time.Now().UTC()})
	events, err := eventlog.MarshalWire(log.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	const id = "activity-fixture"
	if err := session.Save(&session.Session{ID: id, Events: events}); err != nil {
		t.Fatal(err)
	}
	registry := tool.SessionJobsRegistry()
	for _, owner := range []string{id, "different-activity-session"} {
		done := make(chan jobs.Outcome, 1)
		_, err := registry.Start(jobs.Start{Kind: "fixture", OwnerSession: owner, Label: owner, Run: func() jobs.Hooks {
			return jobs.Hooks{Done: done, Cancel: func(string) { done <- jobs.Outcome{} }}
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = registry.ReleaseOwner(owner) })
	}
	s := New(Config{APIKey: "private", BrowserPairingCode: "pair"}, nil)
	defer s.Stop(context.Background())
	path := "/web/sessions/" + id + "/activity"
	if response := browserRequest(s, "GET", path, "", "", ""); response.Code != 401 {
		t.Fatalf("unauthenticated %d", response.Code)
	}
	response := browserRequest(s, "GET", path, "private", "", "")
	var result struct {
		Tasks     []struct{ Subject string }
		Goals     []string
		Reminders []schedule.Item
		Jobs      []sessionJob
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil {
		t.Fatal(response.Code, response.Body.String())
	}
	if len(result.Tasks) != 1 || result.Tasks[0].Subject != "Shared task" || bytes.Contains(response.Body.Bytes(), []byte("private metadata")) || len(result.Goals) != 1 || result.Goals[0] != "review the changes" || len(result.Reminders) != 1 || result.Reminders[0].ID != "r" || len(result.Jobs) != 1 || result.Jobs[0].Label != id {
		t.Fatalf("session activity %+v", result)
	}
}

func TestBrowserReminderCRUDAndColdDelivery(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	// Legacy record exercises the first-journal migration without requiring a model.
	for _, id := range []string{"schedule-owner", "schedule-other"} {
		if err := session.Save(&session.Session{ID: id, Name: id, Messages: []session.Message{{Role: "user", Content: "previous chat"}}, WorkMode: "act"}); err != nil {
			t.Fatal(err)
		}
	}
	const id = "schedule-owner"
	const base = "/web/sessions/" + id + "/reminders"
	const due = "2001-01-01T00:00:00Z"
	const body = `{"prompt":"Read the report","due_at":"` + due + `","interval":"24h"}`
	permissions := BrowserScheduleControls{Create: true, Remove: true}
	client := &captureBrowserImages{ChatClient: engine.NewMockClientForTest()}
	build := func() *Server {
		return New(Config{APIKey: "private", BrowserPairingCode: "pair", BrowserSchedules: func() BrowserScheduleControls { return permissions }}, func(req ChatRequest) (*engine.Session, error) {
			e, err := daemonTestSessionFactory(nil)(req)
			if err == nil {
				e.SetTestClient(client)
			}
			return e, err
		})
	}
	s := build()
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	for _, tc := range []struct {
		token, origin string
		want          int
	}{{"", testWebOrigin, 401}, {"private", "https://example.com", 403}, {"private", "", 403}} {
		if r := browserRequest(s, "POST", base, tc.token, tc.origin, body); r.Code != tc.want {
			t.Fatalf("admission: %d %s", r.Code, r.Body)
		}
	}
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		r := browserRequest(s, method, path, s.apiKey, testWebOrigin, body)
		if r.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.Code, want, r.Body)
		}
		return r.Body.Bytes()
	}
	request("POST", "/web/sessions/unknown/reminders", body, 404)
	request("POST", base, `{"prompt":" ","due_at":"`+due+`"}`, 400)
	request("POST", base, `{"prompt":"bad","due_at":"`+due+`","interval":"0s"}`, 400)
	request("POST", base, `{"prompt":"bad","due_at":"`+due+`","owner":"schedule-other"}`, 400)
	lock, err := session.AcquireExistingLock(id)
	if err != nil {
		t.Fatal(err)
	}
	request("POST", base, body, 409)
	lock.Release()
	permissions.Create = false
	request("POST", base, body, 403)
	permissions.Create = true
	var item schedule.Item
	if err := json.Unmarshal(request("POST", base, body, 201), &item); err != nil || item.ID == "" || item.UpdatedAt.IsZero() {
		t.Fatal(item, err)
	}
	path := base + "/" + item.ID
	other := "/web/sessions/schedule-other/reminders/" + item.ID
	request("PATCH", other, `{"prompt":"replace","due_at":"`+due+`"}`, 404)
	request("DELETE", other, "", 404)
	for _, tc := range []struct{ method, body string }{{"PATCH", body}, {"DELETE", ""}} {
		if r := browserRequest(s, tc.method, path, "", testWebOrigin, tc.body); r.Code != 401 {
			t.Fatal("anonymous mutation", r.Code)
		}
		if r := browserRequest(s, tc.method, path, s.apiKey, "https://example.com", tc.body); r.Code != 403 {
			t.Fatal("cross-site mutation", r.Code)
		}
	}
	const edit = `{"prompt":"Résumé 明日","due_at":"` + due + `"}`
	var response schedule.Item
	if err := json.Unmarshal(request("PATCH", path, edit, 200), &response); err != nil || response.ID != item.ID || response.Interval != "24h" || response.Prompt != "Résumé 明日" {
		t.Fatal(response, err)
	}
	r := httptest.NewRequest("DELETE", testWebOrigin+path, nil)
	r.Header.Set("Origin", testWebOrigin)
	r.Header.Set("Authorization", "Bearer "+s.apiKey)
	r.Header.Set("If-Match", strconv.Quote(item.UpdatedAt.Format(time.RFC3339Nano)))
	w := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(w, r)
	if w.Code != 412 {
		t.Fatalf("stale deletion: %d %s", w.Code, w.Body)
	}
	one := schedule.Item{}
	if err := json.Unmarshal(request("POST", base, `{"prompt":"Only once","due_at":"`+due+`"}`, 201), &one); err != nil {
		t.Fatal(err)
	}
	_ = s.Stop(context.Background())
	s = build()
	request("POST", "/v1/chat", `{"session_id":"schedule-owner","prompt":"continue"}`, 200)
	request("POST", "/v1/chat", `{"session_id":"schedule-owner","prompt":"continue again"}`, 200)
	saved, err := session.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != id || saved.WorkMode != "act" || saved.Messages[0].Content != "previous chat" {
		t.Fatalf("lost durable record metadata/history: name %q, work mode %q, first message %q", saved.Name, saved.WorkMode, saved.Messages[0].Content)
	}
	log, err := eventlog.Rehydrate(saved.Events, nil)
	if err != nil {
		t.Fatal(err)
	}
	active := schedule.Fold(log.Snapshot())
	if len(active) != 1 || active[item.ID].LastDueAt == nil || !active[item.ID].DueAt.After(time.Now()) || len(log.OfType(eventlog.ScheduleDue)) != 2 {
		t.Fatalf("due events: %v", active)
	}
	client.mu.Lock()
	first := client.calls[0]
	client.mu.Unlock()
	for _, want := range []string{"previous chat", response.Message(), one.Message(), "continue"} {
		if !slices.ContainsFunc(first, func(m types.RelayMessage) bool { return m.Content == want }) {
			t.Fatalf("initial resumed inference missing %q", want)
		}
	}
	if !bytes.Contains(request("GET", "/web/sessions/"+id+"/activity", "", 200), []byte(item.ID)) {
		t.Fatal("active recurring reminder absent")
	}
	if bytes.Contains(request("GET", "/web/sessions/schedule-other/activity", "", 200), []byte(item.ID)) {
		t.Fatal("reminder leaked to other session")
	}
	permissions.Remove = false
	request("DELETE", path, "", 403)
	permissions.Remove = true
	request("DELETE", path, "", 204)
	request("DELETE", path, "", 404)
	if bytes.Contains(request("GET", "/web/sessions/"+id+"/activity", "", 200), []byte(item.ID)) {
		t.Fatal("removed reminder still active")
	}
}
