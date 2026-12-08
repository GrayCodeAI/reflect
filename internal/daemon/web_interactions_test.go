package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type browserQuestionClient struct {
	engine.ChatClient
	asked bool
}

func (c *browserQuestionClient) StreamChatContinue(context.Context, []types.RelayMessage, types.ChatOptions, types.ContinuationConfig) (*types.StreamResult, error) {
	events := make(chan types.RelayStreamEvent, 2)
	if c.asked {
		events <- types.RelayStreamEvent{Type: "content", Content: "Answer recorded"}
		events <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn"}
	} else {
		events <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{
			ID: "question-1", Name: "AskUserQuestion",
			Arguments: map[string]any{"question": "Which color?", "options": []string{"green", "blue"}, "other": false},
		}}
		events <- types.RelayStreamEvent{Type: "done", StopReason: "tool_use"}
		c.asked = true
	}
	close(events)
	return &types.StreamResult{Events: events}, nil
}

type respondingBrowser struct {
	*httptest.ResponseRecorder
	onPrompt func(browserPrompt)
}

func (w *respondingBrowser) Write(data []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(data)
	if payload, ok := strings.CutPrefix(string(data), "event: interaction\ndata: "); ok {
		var prompt browserPrompt
		if decodeErr := json.Unmarshal([]byte(payload), &prompt); decodeErr != nil {
			return n, decodeErr
		}
		w.onPrompt(prompt)
	}
	return n, err
}

func TestBrowserAskUserQuestionOverChatStream(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	registry := tool.NewRegistry()
	if err := registry.Register(tool.AskUserQuestionTool{}); err != nil {
		t.Fatal(err)
	}
	s := New(Config{APIKey: "browser-key", BrowserPairingCode: "one-use"}, func(ChatRequest) (*engine.Session, error) {
		client := &browserQuestionClient{ChatClient: engine.NewMockClientForTest()}
		return engine.NewSessionWithClient(client, "test", "test", "", registry, false), nil
	})
	defer s.Stop(context.Background())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"prompt":"Ask before choosing a color for this project."}`))
	r.Header.Set("Authorization", "Bearer "+s.apiKey)
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("X-Reflect-Interactive", "1")
	replies := 0
	w := &respondingBrowser{ResponseRecorder: httptest.NewRecorder(), onPrompt: func(p browserPrompt) {
		body := `{"allow":true}`
		if p.Question != nil {
			if p.Question.Question != "Which color?" || len(p.Question.Options) != 2 || p.Question.Other == nil || *p.Question.Other {
				t.Errorf("lost structured question: %+v", p.Question)
			}
			body = `{"selected":[1]}`
			replies++
		}
		resp := browserRequest(s, "POST", "/web/sessions/"+p.SessionID+"/interactions/"+p.ID, s.apiKey, testWebOrigin, body)
		if resp.Code != 204 {
			t.Errorf("reply status: %d %s", resp.Code, resp.Body)
		}
	}}
	s.server.Handler.ServeHTTP(w, r)
	if replies != 1 || !strings.Contains(w.Body.String(), "Answer recorded") || !strings.Contains(w.Body.String(), "event: done") || !strings.Contains(w.Body.String(), "event: status") {
		t.Fatalf("incomplete interactive stream (%d replies): %s", replies, w.Body)
	}
}

func nextBrowserPrompt(t *testing.T, turn *browserTurn) browserPrompt {
	t.Helper()
	select {
	case event := <-turn.events:
		if p, ok := event.payload.(browserPrompt); ok && event.name == "interaction" {
			return p
		}
		t.Fatalf("unexpected browser event: %+v", event)
	case <-time.After(2 * time.Second):
		t.Fatal("missing interaction")
	}
	return browserPrompt{}
}

func TestBrowserApprovalScopedSingleUse(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	s := New(Config{APIKey: "test-key", BrowserPairingCode: "test-pair"}, daemonTestSessionFactory(nil))
	defer s.Stop(context.Background())
	for _, allow := range []bool{false, true} {
		ctx, stop := context.WithCancel(t.Context())
		turn := &browserTurn{ctx: ctx, session: "one", events: make(chan browserEvent, 8), pending: &s.browserPrompts}
		sess, err := s.newSession(ChatRequest{})
		if err != nil {
			t.Fatal(err)
		}
		turn.attach(sess)
		replied := make(chan bool, 1)
		go sess.PermSvc().PermissionFn()(safety.PermissionRequest{Context: ctx, PermissionRequest: policy.PermissionRequest{
			ToolName: "Read", ToolID: "read", Identity: "README.md",
		}, Response: replied})
		p := nextBrowserPrompt(t, turn)
		if p.Permission.Identity != "README.md" || p.Permission.ToolName != "Read" {
			t.Fatalf("approval identity: %+v", p.Permission)
		}
		path := "/web/sessions/one/interactions/" + p.ID
		for _, tc := range []struct {
			path, key, origin, body string
			status                  int
		}{
			{path, "", testWebOrigin, `{"allow":true}`, http.StatusUnauthorized},
			{path, s.apiKey, "https://example.org", `{"allow":true}`, http.StatusForbidden},
			{"/web/sessions/two/interactions/" + p.ID, s.apiKey, testWebOrigin, `{"allow":true}`, http.StatusNotFound},
			{path, s.apiKey, testWebOrigin, `{"text":"yes"}`, http.StatusBadRequest},
		} {
			if res := browserRequest(s, "POST", tc.path, tc.key, tc.origin, tc.body); res.Code != tc.status {
				t.Fatalf("invalid approval got %d want %d", res.Code, tc.status)
			}
		}
		body := `{"allow":false}`
		if allow {
			body = `{"allow":true}`
		}
		var wg sync.WaitGroup
		codes := make(chan int, 2)
		for range 2 {
			wg.Go(func() { codes <- browserRequest(s, "POST", path, s.apiKey, testWebOrigin, body).Code })
		}
		wg.Wait()
		first, second := <-codes, <-codes
		if !((first == 204 && second == 404) || (first == 404 && second == 204)) {
			t.Fatalf("duplicate replies: %d, %d", first, second)
		}
		select {
		case result := <-replied:
			if result != allow {
				t.Fatalf("approval decision: got %t want %t", result, allow)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("approval did not reach the engine")
		}
		stop()
	}
}

func TestBrowserQuestionCancellationAndAnswers(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	s := New(Config{APIKey: "test-key", BrowserPairingCode: "test-pair"}, nil)
	defer s.Stop(context.Background())
	other := false
	for _, cancelSource := range []string{"answer", "turn", "tool"} {
		ctx, disconnect := context.WithCancel(t.Context())
		toolCtx, cancelTool := context.WithCancel(t.Context())
		turn := &browserTurn{ctx: ctx, session: "session", events: make(chan browserEvent, 8), pending: &s.browserPrompts}
		type answerResult struct {
			text string
			err  error
		}
		done := make(chan answerResult, 1)
		go func() {
			p := browserPrompt{Question: &tool.AskUserInput{Question: "Which items?", Options: []string{"first", "second"}, MultiSelect: true, Other: &other}}
			a, err := turn.ask(toolCtx, p)
			var text string
			if err == nil {
				text, err = a.answer(p)
			}
			done <- answerResult{text, err}
		}()
		p := nextBrowserPrompt(t, turn)
		path := "/web/sessions/session/interactions/" + p.ID
		switch cancelSource {
		case "turn":
			disconnect()
		case "tool":
			cancelTool()
		default:
			for _, bad := range []string{`{"allow":true}`, `{"selected":[2]}`, `{"selected":[0,0]}`, `{"text":"unlisted"}`} {
				if resp := browserRequest(s, "POST", path, s.apiKey, testWebOrigin, bad); resp.Code != 400 {
					t.Fatalf("bad choice %s: %d", bad, resp.Code)
				}
			}
			if resp := browserRequest(s, "POST", path, s.apiKey, testWebOrigin, `{"selected":[1,0]}`); resp.Code != 204 {
				t.Fatalf("valid choice failed: %d", resp.Code)
			}
		}
		select {
		case result := <-done:
			if (cancelSource == "answer" && (result.text != "second\nfirst" || result.err != nil)) || (cancelSource != "answer" && result.err == nil) {
				t.Fatalf("%s: %+v", cancelSource, result)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s left a blocked question", cancelSource)
		}
		if resp := browserRequest(s, "POST", path, s.apiKey, testWebOrigin, `{"dismiss":true}`); resp.Code != 404 {
			t.Fatalf("late answer accepted: %d", resp.Code)
		}
		disconnect()
		cancelTool()
	}
}
