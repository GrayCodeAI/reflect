package acp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// holdAt makes the model wait before answer n until release is closed or the
// request is cancelled. reached is closed when it gets there.
func holdAt(m *modelScript, n int) (reached, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	m.wait = func(ctx context.Context, i int) {
		if i == n {
			close(reached)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	return reached, release
}

func TestCloseEndsTheRunningTurn(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("never sent"), says("hello again")}}
	reached, _ := holdAt(model, 0)
	c := connect(t, durableServer(t, model), nil)
	id := c.newSession(t.TempDir())
	turn := c.begin("session/prompt", promptOf(id, "think hard"))
	<-reached
	c.ok("session/close", map[string]any{"sessionId": id}, nil)
	var got struct{ StopReason string }
	if err := json.Unmarshal(c.reply(turn).Result, &got); err != nil || got.StopReason != "cancelled" {
		t.Fatalf("the turn ended with %q, %v", got.StopReason, err)
	}
	c.ok("session/close", map[string]any{"sessionId": id}, nil) // already closed
	if reply := c.do("session/prompt", promptOf(id, "hello")); reply.Error == nil || reply.Error.Code != errCodeResourceNotFound {
		t.Fatalf("a closed session answered %s %+v", reply.Result, reply.Error)
	}
	// The prompt was kept and the session is free to be opened again.
	c.ok("session/load", map[string]any{"sessionId": id}, nil)
	c.updated("the interrupted prompt", func(u map[string]any) bool {
		return u["sessionUpdate"] == "user_message_chunk" && textOf(u) == "think hard"
	})
	if reason := c.prompt(id, "hello"); reason != "end_turn" {
		t.Fatalf("stop reason %q", reason)
	}
	// An idle session is closed before the next request is looked at, even
	// while its title is being generated.
	closed := c.begin("session/close", map[string]any{"sessionId": id})
	c.ok("session/load", map[string]any{"sessionId": id}, nil)
	if reply := c.reply(closed); reply.Error != nil {
		t.Fatalf("close: %+v", reply.Error)
	}
}

// Moving a session to another folder replaces it. The title request of the old
// one must not save its state over the new one's.
func TestMovingASessionGivesUpItsTitleRequest(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hi"), says("Generated")}}
	reached, _ := holdAt(model, 1)
	srv := durableServer(t, model)
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	c.prompt(id, "hello")
	<-reached
	next := resolved(t, t.TempDir())
	c.ok("session/load", map[string]any{"sessionId": id, "cwd": next}, nil)
	if saved, err := session.Load(id); err != nil || saved.CWD != next || len(saved.Messages) != 2 {
		t.Fatalf("saved %+v, %v", saved, err)
	}
	c.prompt(id, "read the parser") // titles the moved session
	c.updated("title", func(u map[string]any) bool { return u["title"] == "Generated" })
}

func listed(c *liveClient) map[string]string {
	c.t.Helper()
	var got struct {
		Sessions []struct{ SessionID, Title string }
	}
	c.ok("session/list", map[string]any{}, &got)
	titles := map[string]string{}
	for _, s := range got.Sessions {
		titles[s.SessionID] = s.Title
	}
	return titles
}

func TestDeleteRemovesSessionsOpenOrNot(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hi")}}
	reached, _ := holdAt(model, 0)
	c := connect(t, durableServer(t, model), nil)
	for _, id := range []string{"stored", "kept"} {
		save(t, &session.Session{ID: id, CWD: t.TempDir(), Messages: []session.Message{{Role: "user", Content: "x"}}})
	}
	open := c.newSession(t.TempDir())
	turn := c.begin("session/prompt", promptOf(open, "hello"))
	<-reached
	for _, id := range []string{"stored", open, open, "never-was", "../../etc/passwd"} {
		var got map[string]any
		c.ok("session/delete", map[string]any{"sessionId": id}, &got)
		if len(got) != 0 {
			t.Errorf("deleting %q returned %v", id, got)
		}
	}
	c.reply(turn)
	if got := listed(c); len(got) != 1 || got["kept"] == "" {
		t.Fatalf("left: %v", got)
	}
}

func TestSessionsInUseElsewhereAreLeftAlone(t *testing.T) {
	c := connect(t, durableServer(t, nil), nil)
	save(t, &session.Session{ID: "busy", CWD: t.TempDir(), Name: "Old", Messages: []session.Message{{Role: "user", Content: "x"}}})
	lock, err := lockSession("busy") // another process
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	for method, params := range map[string]any{
		"session/delete":    map[string]any{"sessionId": "busy"},
		"session/set_title": map[string]any{"sessionId": "busy", "title": "New"},
	} {
		if reply := c.do(method, params); reply.Error == nil {
			t.Errorf("%s changed a session that is open elsewhere", method)
		}
	}
	if got := listed(c); got["busy"] != "Old" {
		t.Fatalf("sessions %v", got)
	}
}

func TestSetTitle(t *testing.T) {
	c := connect(t, durableServer(t, nil), nil)
	save(t, &session.Session{ID: "stored", CWD: t.TempDir(), Messages: []session.Message{{Role: "user", Content: "x"}}})
	open := c.newSession(t.TempDir())
	for _, id := range []string{"stored", open} {
		var got struct{ Title string }
		c.ok("session/set_title", map[string]any{"sessionId": id, "title": "  Fix\n the   parser "}, &got)
		if got.Title != "Fix the parser" || listed(c)[id] != "Fix the parser" {
			t.Errorf("%s: stored %q, listed %q", id, got.Title, listed(c)[id])
		}
	}
	for name, tc := range map[string]struct {
		id, title string
		code      int
	}{
		"empty":           {open, " \n", errCodeInvalidParams},
		"unknown session": {"nope", "x", errCodeResourceNotFound},
	} {
		if reply := c.do("session/set_title", map[string]any{"sessionId": tc.id, "title": tc.title}); reply.Error == nil || reply.Error.Code != tc.code {
			t.Errorf("%s: %s %+v, want code %d", name, reply.Result, reply.Error, tc.code)
		}
	}
}

// Generating a title takes a model request. The answer must not wait for it.
func TestReplyDoesNotWaitForTheTitle(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hi"), says("Say hello")}}
	reached, release := holdAt(model, 1)
	c := connect(t, durableServer(t, model), nil)
	id := c.newSession(t.TempDir())
	c.prompt(id, "hello") // the title request is still unanswered
	<-reached
	c.prompt(id, "read the parser") // and holds up no other prompt
	close(release)
	c.updated("title", func(u map[string]any) bool { return u["title"] == "Say hello" })
	if got := listed(c)[id]; got != "Say hello" {
		t.Fatalf("listed as %q", got)
	}
}

func TestGeneratedTitleYieldsToTheUsers(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hi"), says("Generated")}}
	reached, release := holdAt(model, 1)
	srv := durableServer(t, model)
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	c.prompt(id, "hello")
	<-reached
	as := srv.lookupSession(id)
	c.ok("session/set_title", map[string]any{"sessionId": id, "title": "Mine"}, nil)
	close(release)
	as.work.Wait()
	if got := listed(c)[id]; got != "Mine" {
		t.Fatalf("listed as %q", got)
	}
	for _, u := range c.updates("session_info_update") {
		t.Errorf("sent %v after the user named the session", u)
	}
}

// The step a turn is in when the process dies is lost, not the whole turn.
func TestRunningTurnIsSavedAsItGoes(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{calls("a", "Read", nil), says("done")}}
	model.turns[0] = slices.Insert(model.turns[0], 1, types.RelayStreamEvent{Type: "usage", Usage: &types.RelayUsage{PromptTokens: 10, CompletionTokens: 5}})
	reached, release := holdAt(model, 1)
	srv := durableServer(t, model, countingTool{"Read", newCounter()})
	c := connect(t, srv, allow)
	id := c.newSession(t.TempDir())
	turn := c.begin("session/prompt", promptOf(id, "fix the parser"))
	<-reached
	saved, err := session.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Messages) == 0 || saved.Messages[0].Content != "fix the parser" {
		t.Fatalf("saved %+v while the turn runs", saved.Messages)
	}
	as := srv.lookupSession(id)
	as.mu.Lock()
	as.savedAt = time.Now().Add(-time.Minute)
	as.mu.Unlock()
	as.checkpoint(false)
	if saved, err = session.Load(id); err != nil || len(saved.Messages) != 3 || len(saved.Messages[2].ToolResults) != 1 {
		t.Fatalf("saved %+v, %v; want the finished step", saved, err)
	}
	close(release)
	c.reply(turn)
}

func TestQuestionsUseTheClientsForm(t *testing.T) {
	no := false
	for name, tc := range map[string]struct {
		question tool.AskUserInput
		field    string // the answer's schema
		other    bool
		reply    any
		want     string
		failure  string
	}{
		"choice":     {tool.AskUserInput{Question: "Which?", Options: []string{"a", "b"}}, `{"enum":["a","b"],"title":"Answer","type":"string"}`, true, accept(map[string]any{"answer": "b"}), "b", ""},
		"own answer": {tool.AskUserInput{Question: "Which?", Options: []string{"a", "b"}}, `{"enum":["a","b"],"title":"Answer","type":"string"}`, true, accept(map[string]any{"answer__other": "c"}), "c", ""},
		"several":    {tool.AskUserInput{Question: "Which?", Options: []string{"a", "b"}, MultiSelect: true, Other: &no}, `{"items":{"enum":["a","b"],"type":"string"},"title":"Answer","type":"array"}`, false, accept(map[string]any{"answer": []string{"a", "b"}}), "a, b", ""},
		"text":       {tool.AskUserInput{Question: "Why?"}, `{"title":"Answer","type":"string"}`, false, accept(map[string]any{"answer": "because"}), "because", ""},
		"declined":   {tool.AskUserInput{Question: "Why?"}, `{"title":"Answer","type":"string"}`, false, map[string]any{"action": "decline"}, "", "dismissed"},
		"cancelled":  {tool.AskUserInput{Question: "Why?", CancelMessage: "keep the default"}, `{"title":"Answer","type":"string"}`, false, map[string]any{"action": "cancel"}, "", "keep the default"},
		"empty":      {tool.AskUserInput{Question: "Why?"}, `{"title":"Answer","type":"string"}`, false, accept(map[string]any{"answer": " "}), "", "without an answer"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := durableServer(t, nil)
			var asked rpcMessage
			c := connect(t, srv, func(m rpcMessage) any { asked = m; return tc.reply })
			c.ok("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}}, nil)
			id := c.newSession(t.TempDir())
			got, err := srv.askUser(context.Background(), id, tc.question)
			if got != tc.want || (tc.failure == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.failure)) {
				t.Fatalf("answer %q, %v; want %q, %q", got, err, tc.want, tc.failure)
			}
			var p struct {
				SessionID, Mode, Message string
				RequestedSchema          struct {
					Type       string
					Properties map[string]json.RawMessage
					Required   []string
				}
			}
			if err := json.Unmarshal(asked.Params, &p); err != nil {
				t.Fatal(err)
			}
			if asked.Method != "elicitation/create" || p.SessionID != id || p.Mode != "form" || p.Message != tc.question.Question || p.RequestedSchema.Type != "object" {
				t.Fatalf("asked with %s %s", asked.Method, asked.Params)
			}
			_, other := p.RequestedSchema.Properties["answer__other"]
			if string(p.RequestedSchema.Properties["answer"]) != tc.field || other != tc.other || (len(p.RequestedSchema.Required) == 0) != tc.other {
				t.Fatalf("form %s", asked.Params)
			}
		})
	}
}

func accept(content map[string]any) any {
	return map[string]any{"action": "accept", "content": content}
}

func TestQuestionsWithoutFormsUseReflectsOwnMethod(t *testing.T) {
	for name, caps := range map[string]any{
		"no capabilities": nil,
		"null form":       map[string]any{"elicitation": map[string]any{"form": nil}},
		"only url":        map[string]any{"elicitation": map[string]any{"url": map[string]any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := durableServer(t, nil)
			c := connect(t, srv, func(m rpcMessage) any {
				if m.Method != "session/askUser" {
					t.Errorf("asked with %s", m.Method)
				}
				return map[string]any{"answer": "yes"}
			})
			c.ok("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": caps}, nil)
			if got, err := srv.askUser(context.Background(), c.newSession(t.TempDir()), tool.AskUserInput{Question: "Go on?"}); got != "yes" || err != nil {
				t.Fatalf("answer %q, %v", got, err)
			}
		})
	}
}

// An open question ends with its turn, not after some minutes.
func TestQuestionEndsWithItsTurn(t *testing.T) {
	srv := durableServer(t, nil)
	asked := make(chan struct{})
	c := connect(t, srv, func(rpcMessage) any { close(asked); return nil })
	id := c.newSession(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	failed := make(chan error, 1)
	go func() {
		_, err := srv.askUser(ctx, id, tool.AskUserInput{Question: "Go on?"})
		failed <- err
	}()
	<-asked
	cancel()
	select {
	case err := <-failed:
		if err == nil {
			t.Fatal("a cancelled question was answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the question outlived its turn")
	}
}

func TestUsageIsReportedWithAKnownCostOnly(t *testing.T) {
	cost.RegisterLivePricing("priced-model", 1, 10)
	for name, tc := range map[string]struct {
		model string
		cost  any
	}{
		"known price":   {"priced-model", map[string]any{"amount": 0.0015, "currency": "USD"}},
		"unknown price": {"mystery-model", nil},
	} {
		t.Run(name, func(t *testing.T) {
			answer := says("hi")
			answer[1].Usage = &types.RelayUsage{PromptTokens: 1000, CompletionTokens: 50}
			model := &modelScript{turns: [][]types.RelayStreamEvent{answer, says("Title")}}
			srv := durableServer(t, model)
			srv.SetModelSource(&fakeModels{list: []Model{{Provider: "test", ID: tc.model}}})
			c := connect(t, srv, nil)
			id := c.newSession(t.TempDir())
			c.ok("session/set_config_option", setOption(id, "model", "test/"+tc.model), nil)
			c.prompt(id, "hello")
			got := c.updates("usage_update")
			if len(got) != 1 || got[0]["used"] != 1050.0 || got[0]["size"].(float64) <= 0 {
				t.Fatalf("usage %v", got)
			}
			if a, b := string(mustRaw(got[0]["cost"])), string(mustRaw(tc.cost)); a != b {
				t.Fatalf("cost %s, want %s", a, b)
			}
		})
	}
}

func TestLoadingAnUnknownSession(t *testing.T) {
	c := connect(t, durableServer(t, nil), nil)
	for _, method := range []string{"session/load", "session/resume", "session/status", "session/set_mode", "session/events"} {
		reply := c.do(method, map[string]any{"sessionId": "nope", "modeId": "plan"})
		if reply.Error == nil || reply.Error.Code != errCodeResourceNotFound || !strings.Contains(string(mustRaw(reply.Error.Data)), `"nope"`) {
			t.Errorf("%s: %s %+v", method, reply.Result, reply.Error)
		}
	}
}

// A client that isn't told keeps asking the user something nobody waits for.
func TestOpenRequestsAreWithdrawn(t *testing.T) {
	for name, end := range map[string]func(c *liveClient, session string, turn int){
		"session closed": func(c *liveClient, session string, _ int) {
			c.ok("session/close", map[string]any{"sessionId": session}, nil)
		},
		"turn cancelled": func(c *liveClient, session string, _ int) {
			c.send(rpcMessage{JSONRPC: "2.0", Method: "session/cancel", Params: mustRaw(map[string]any{"sessionId": session})})
		},
		"prompt withdrawn": func(c *liveClient, _ string, turn int) {
			c.send(rpcMessage{JSONRPC: "2.0", Method: "$/cancel_request", Params: mustRaw(map[string]any{"requestId": turn})})
		},
	} {
		t.Run(name, func(t *testing.T) {
			runs := newCounter()
			model := &modelScript{turns: [][]types.RelayStreamEvent{calls("a", "Bash", map[string]any{"command": "make deploy"}), says("no")}}
			c := connect(t, durableServer(t, model, countingTool{"Bash", runs}), nil) // nobody answers
			id := c.newSession(t.TempDir())
			turn := c.begin("session/prompt", promptOf(id, "deploy"))
			asked := c.until("permission request", func(m rpcMessage) bool { return m.Method == "session/request_permission" })
			end(c, id, turn)
			c.until("withdrawal", func(m rpcMessage) bool {
				var p struct{ RequestID json.RawMessage }
				return m.Method == "$/cancel_request" && json.Unmarshal(m.Params, &p) == nil && string(p.RequestID) == string(asked.ID)
			})
			var got struct{ StopReason string }
			if err := json.Unmarshal(c.reply(turn).Result, &got); err != nil || got.StopReason != "cancelled" {
				t.Fatalf("stop reason %q, %v", got.StopReason, err)
			}
			// The late answer changes nothing.
			c.send(rpcMessage{JSONRPC: "2.0", ID: asked.ID, Result: mustRaw(outcome("allow"))})
			c.ok("session/list", map[string]any{}, nil)
			if runs.Load() != 0 {
				t.Fatal("the tool ran")
			}
		})
	}
}
