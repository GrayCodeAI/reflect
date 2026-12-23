package acp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// fakeModels is a model list. Providers in gone can't be used.
type fakeModels struct {
	list []Model
	gone map[string]bool
}

func (f *fakeModels) Models(context.Context) ([]Model, error) { return f.list, nil }

func (f *fakeModels) Use(sess *engine.Session, provider, model string) error {
	if f.gone[provider] {
		return errors.New("provider is not set up")
	}
	sess.SetProvider(provider)
	sess.SetModel(model)
	return nil
}

func someModels() *fakeModels {
	return &fakeModels{gone: map[string]bool{}, list: []Model{
		{Provider: "test", ID: "mock-model", Name: "Mock", ProviderName: "Test"},
		{Provider: "local", ID: "team/coder", Name: "Coder", ProviderName: "My computer", Description: "32k context · free"},
	}}
}

type configOption struct {
	ID, Category, Type, CurrentValue string
	Options                          []struct {
		Value, Name, Description, Group string
		Options                         []struct{ Value, Name, Description string }
	}
}

type configReply struct{ ConfigOptions []configOption }

func (r configReply) current(id string) string {
	for _, o := range r.ConfigOptions {
		if o.ID == id {
			return o.CurrentValue
		}
	}
	return "no option " + id
}

func setOption(session, id, value string) map[string]any {
	return map[string]any{"sessionId": session, "configId": id, "value": value}
}

func TestAModelIsOfferedOnlyWhenThereIsOne(t *testing.T) {
	srv := NewServer(func() (*engine.Session, error) {
		return engine.NewSession("", "", "test", tool.NewRegistry()), nil
	})
	models := &fakeModels{}
	srv.SetModelSource(models)
	c := connect(t, srv, nil)
	for _, want := range []string{"no option model", "/"} {
		var got configReply
		c.ok("session/new", map[string]any{"cwd": t.TempDir()}, &got)
		if value := got.current("model"); value != want {
			t.Errorf("with %d models the current one is %q, want %q", len(models.list), value, want)
		}
		models.list = someModels().list
	}
}

func TestSessionsOfferTheirOptions(t *testing.T) {
	srv := durableServer(t, nil)
	srv.SetModelSource(someModels())
	c := connect(t, srv, nil)
	var got struct {
		SessionID string
		configReply
	}
	c.ok("session/new", map[string]any{"cwd": t.TempDir()}, &got)
	var ids []string
	for _, o := range got.ConfigOptions {
		ids = append(ids, o.ID+"/"+o.Category+"/"+o.Type+"="+o.CurrentValue)
	}
	want := []string{"mode/mode/select=act", "model/model/select=test/mock-model", "approvals/_approvals/select=manual"}
	if !slices.Equal(ids, want) {
		t.Fatalf("options %v, want %v", ids, want)
	}
	groups := got.ConfigOptions[1].Options
	if len(groups) != 2 || groups[1].Name != "My computer" || groups[1].Options[0].Value != "local/team/coder" || groups[1].Options[0].Description == "" {
		t.Fatalf("models are not grouped by provider: %+v", groups)
	}
	for _, method := range []string{"session/load", "session/resume"} {
		var loaded configReply
		c.ok(method, map[string]any{"sessionId": got.SessionID}, &loaded)
		if len(loaded.ConfigOptions) != 3 {
			t.Errorf("%s returned options %+v", method, loaded)
		}
	}
}

func TestChosenModelIsUsedAndRemembered(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hello")}}
	srv := durableServer(t, model)
	srv.SetModelSource(someModels())
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	var got configReply
	c.ok("session/set_config_option", setOption(id, "model", "local/team/coder"), &got)
	if got.current("model") != "local/team/coder" || got.current("mode") != "act" {
		t.Fatalf("the reply must hold every option with its value: %+v", got)
	}
	c.prompt(id, "hi")
	if asked := model.requests()[0]; asked.Provider != "local" || asked.Model != "team/coder" {
		t.Fatalf("the prompt went to %s/%s", asked.Provider, asked.Model)
	}
	c.ok("session/close", map[string]any{"sessionId": id}, nil)
	got = configReply{}
	c.ok("session/load", map[string]any{"sessionId": id}, &got)
	if got.current("model") != "local/team/coder" {
		t.Fatalf("the loaded session uses %s", got.current("model"))
	}
	// Moving the session to another folder rebuilds it.
	got = configReply{}
	c.ok("session/load", map[string]any{"sessionId": id, "cwd": t.TempDir()}, &got)
	if got.current("model") != "local/team/coder" {
		t.Fatalf("the moved session uses %s", got.current("model"))
	}
}

// A session that nobody chose a model for follows the configuration.
func TestSessionWithoutAChoiceFollowsTheConfiguration(t *testing.T) {
	srv := durableServer(t, nil)
	srv.SetModelSource(someModels())
	c := connect(t, srv, nil)
	save(t, &session.Session{ID: "saved", CWD: t.TempDir(), Provider: "local", Model: "team/coder", Messages: []session.Message{{Role: "user", Content: "x"}}})
	var got configReply
	c.ok("session/load", map[string]any{"sessionId": "saved"}, &got)
	if got.current("model") != "test/mock-model" {
		t.Fatalf("the loaded session uses %s", got.current("model"))
	}
}

// Sending the conversation of a private model to some other provider because
// the private one is gone would leak it.
func TestUnavailableChosenModelIsNotReplaced(t *testing.T) {
	model := &modelScript{turns: [][]types.RelayStreamEvent{says("hello")}}
	srv := durableServer(t, model)
	models := someModels()
	models.gone["local"] = true
	srv.SetModelSource(models)
	c := connect(t, srv, nil)
	save(t, &session.Session{ID: "saved", CWD: t.TempDir(), Provider: "local", Model: "team/coder", ModelChosen: true, Messages: []session.Message{{Role: "user", Content: "x"}}})
	var got configReply
	c.ok("session/load", map[string]any{"sessionId": "saved"}, &got)
	if got.current("model") != "local/team/coder" {
		t.Fatalf("the session shows %s", got.current("model"))
	}
	reply := c.do("session/prompt", promptOf("saved", "go on"))
	if reply.Error == nil || !strings.Contains(reply.Error.Message, "local/team/coder") || !strings.Contains(reply.Error.Message, "Choose another model") {
		t.Fatalf("prompt = %s %+v, want an error that names the model", reply.Result, reply.Error)
	}
	if n := len(model.requests()); n != 0 {
		t.Fatalf("%d requests were sent", n)
	}
	c.ok("session/set_config_option", setOption("saved", "model", "test/mock-model"), nil)
	if reason := c.prompt("saved", "go on"); reason != "end_turn" {
		t.Fatalf("after choosing another model the turn ended with %q", reason)
	}
}

func TestModelChosenDuringATurnAppliesToTheNext(t *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	model := &modelScript{turns: [][]types.RelayStreamEvent{calls("a", "Read", nil), says("done")}}
	model.wait = func(_ context.Context, n int) {
		if n == 0 {
			close(started)
			<-proceed
		}
	}
	srv := durableServer(t, model, countingTool{"Read", newCounter()})
	srv.SetModelSource(someModels())
	c := connect(t, srv, allow)
	id := c.newSession(t.TempDir())
	turn := c.begin("session/prompt", promptOf(id, "read the parser"))
	<-started
	var got configReply
	c.ok("session/set_config_option", setOption(id, "model", "local/team/coder"), &got)
	if got.current("model") != "local/team/coder" {
		t.Fatalf("the choice isn't shown: %+v", got)
	}
	close(proceed)
	c.reply(turn)
	c.prompt(id, "read it again")
	var used []string
	for _, asked := range model.requests() {
		used = append(used, asked.Provider)
	}
	if !slices.Equal(used[:2], []string{"test", "test"}) || !slices.Contains(used[2:], "local") {
		t.Fatalf("requests went to %v; a turn must finish with the model it started with\n%s", used, transcript(c.messages()))
	}
}

func TestInvalidOptionsAreRefused(t *testing.T) {
	srv := durableServer(t, nil)
	srv.SetModelSource(someModels())
	c := connect(t, srv, nil)
	id := c.newSession(t.TempDir())
	for name, tc := range map[string]struct {
		params any
		code   int
	}{
		"unknown option":  {setOption(id, "speed", "fast"), errCodeInvalidParams},
		"unknown mode":    {setOption(id, "mode", "chaos"), errCodeInvalidParams},
		"unknown level":   {setOption(id, "approvals", "always"), errCodeInvalidParams},
		"unlisted model":  {setOption(id, "model", "cloud/gpt"), errCodeInvalidParams},
		"no value":        {map[string]any{"sessionId": id, "configId": "mode"}, errCodeInvalidParams},
		"unknown session": {setOption("nope", "mode", "plan"), errCodeResourceNotFound},
	} {
		if reply := c.do("session/set_config_option", tc.params); reply.Error == nil || reply.Error.Code != tc.code {
			t.Errorf("%s: got %s %+v, want code %d", name, reply.Result, reply.Error, tc.code)
		}
	}
	var got configReply
	c.ok("session/load", map[string]any{"sessionId": id}, &got)
	if got.current("mode") != "act" || got.current("model") != "test/mock-model" || got.current("approvals") != "manual" {
		t.Fatalf("a refused change changed something: %+v", got)
	}
}

// Clients know modes or options or both: a change by one shows in the other.
func TestModeAndOptionStayInStep(t *testing.T) {
	c := connect(t, durableServer(t, nil), nil)
	id := c.newSession(t.TempDir())
	c.ok("session/set_config_option", setOption(id, "mode", "plan"), nil)
	c.updated("mode update", func(u map[string]any) bool {
		return u["sessionUpdate"] == "current_mode_update" && u["currentModeId"] == "plan"
	})
	c.ok("session/set_mode", map[string]any{"sessionId": id, "modeId": "review"}, nil)
	c.updated("option update", func(u map[string]any) bool {
		if u["sessionUpdate"] != "config_option_update" {
			return false
		}
		mode := u["configOptions"].([]any)[0].(map[string]any)
		return mode["id"] == "mode" && mode["currentValue"] == "review"
	})
}

func TestApprovalsOptionDecidesWhenToAsk(t *testing.T) {
	runs := newCounter()
	model := &modelScript{turns: [][]types.RelayStreamEvent{
		calls("a", "Bash", map[string]any{"command": "make deploy"}), says("done"), says("Title"),
		calls("b", "Bash", map[string]any{"command": "make deploy"}), says("done"),
	}}
	srv := durableServer(t, model, builtinTool{countingTool{"Bash", runs}})
	c := connect(t, srv, func(rpcMessage) any { return outcome("reject") })
	id := c.newSession(t.TempDir())
	c.prompt(id, "deploy")
	if n := len(permissionCalls(t, c.messages())); n != 1 || runs.Load() != 0 {
		t.Fatalf("asked %d times, ran %d times", n, runs.Load())
	}
	c.updated("title", func(u map[string]any) bool { return u["sessionUpdate"] == "session_info_update" })
	c.ok("session/set_config_option", setOption(id, "approvals", "yolo"), nil)
	if level := srv.lookupSession(id).sess.PermSvc().RuntimeState().Autonomy; level != safety.AutonomyYOLO {
		t.Fatalf("level = %s", level)
	}
	c.prompt(id, "deploy")
	if n := len(permissionCalls(t, c.messages())); n != 1 || runs.Load() != 1 {
		t.Fatalf("after the change: asked %d times, ran %d times", n, runs.Load())
	}
}

// builtinTool is a tool of Reflect's own; other tools always need approval.
type builtinTool struct{ countingTool }

func (builtinTool) Untrusted() bool { return false }
