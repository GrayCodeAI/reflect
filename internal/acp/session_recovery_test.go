package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/flags"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	contracts "github.com/GrayCodeAI/relay/tools"
)

// scriptedClient answers each model call with the next turn, then repeats the
// last.
type scriptedClient struct {
	turns [][]types.RelayStreamEvent
	calls int
}

func (c *scriptedClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (c *scriptedClient) StreamChatContinue(context.Context, []types.RelayMessage, types.ChatOptions, types.ContinuationConfig) (*types.StreamResult, error) {
	turn := c.turns[min(c.calls, len(c.turns)-1)]
	c.calls++
	ch := make(chan types.RelayStreamEvent, len(turn))
	for _, ev := range turn {
		ch <- ev
	}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func (c *scriptedClient) ManagesResilience() bool { return true }

// countingTool counts its runs, under any name.
type countingTool struct {
	name string
	runs *atomic.Int32
}

func (c countingTool) Name() string             { return c.name }
func (countingTool) Description() string        { return "test tool" }
func (countingTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (countingTool) Untrusted() bool            { return true }
func (c countingTool) Execute(context.Context, json.RawMessage) (string, error) {
	c.runs.Add(1)
	return "ran", nil
}

// durableServer is a workspace server with an isolated session store.
func durableServer(t *testing.T, client engine.ChatClient, tools ...tool.Tool) *Server {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	return NewWorkspaceServer(func(cwd string) (*engine.Session, error) {
		s := engine.NewSession("test", "mock-model", "test", tool.NewRegistry(tools...))
		if client == nil {
			client = engine.NewMockClientForTest()
		}
		s.SetTestClient(client)
		s.SetWorkingDir(cwd)
		return s, nil
	})
}

func request(id int, method string, params any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return string(b)
}

func replyTo(t *testing.T, msgs []rpcMessage, id int) rpcMessage {
	t.Helper()
	for _, m := range msgs {
		if hasID(m, id) && m.Method == "" {
			return m
		}
	}
	t.Fatalf("no reply to request %d", id)
	return rpcMessage{}
}

func updates(t *testing.T, msgs []rpcMessage) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range msgs {
		if m.Method != "session/update" {
			continue
		}
		var p struct {
			Update map[string]any `json:"update"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Update)
	}
	return out
}

func textOf(update map[string]any) string {
	content, _ := update["content"].(map[string]any)
	text, _ := content["text"].(string)
	return text
}

func save(t *testing.T, s *session.Session) {
	t.Helper()
	if err := session.Save(s); err != nil {
		t.Fatal(err)
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInitializeAdvertisesWhatTheServerDoes(t *testing.T) {
	msgs := runServer(t, testFactory, []string{request(1, "initialize", map[string]any{"protocolVersion": 1})})
	var got struct {
		AgentCapabilities struct {
			LoadSession         bool
			McpCapabilities     map[string]bool
			SessionCapabilities map[string]any
		}
		AgentInfo struct{ Name string }
	}
	if err := json.Unmarshal(replyTo(t, msgs, 1).Result, &got); err != nil {
		t.Fatal(err)
	}
	caps := got.AgentCapabilities
	for _, name := range []string{"list", "resume", "close", "delete", "title"} {
		if caps.SessionCapabilities[name] == nil {
			t.Errorf("sessionCapabilities.%s is missing", name)
		}
	}
	if !caps.LoadSession || caps.McpCapabilities["http"] || got.AgentInfo.Name != "reflect" {
		t.Errorf("initialize = %+v", got)
	}
}

func TestLoadReplaysToolActivityWithoutRunningIt(t *testing.T) {
	var runs atomic.Int32
	srv := durableServer(t, nil, countingTool{"Read", &runs}, countingTool{"Bash", &runs})
	cwd := resolved(t, t.TempDir())
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	call := func(id, name string, args map[string]any) contracts.ToolCall {
		return contracts.ToolCall{ID: id, Name: name, Arguments: args}
	}
	save(t, &session.Session{ID: "saved", CWD: cwd, Messages: []session.Message{
		{Role: "user", Content: "fix it"},
		{Role: "assistant", Content: " ", Thinking: " ", ToolUse: []contracts.ToolCall{
			call("a", "Read", map[string]any{"file_path": "x.go"}),
			call("b", "Bash", map[string]any{"command": "deploy " + secret}),
		}},
		{Role: "user", Content: "package x", ToolResults: []contracts.ToolResult{{ToolUseID: "a", Content: "package x"}}},
		{Role: "user", Content: "boom", ToolResults: []contracts.ToolResult{{ToolUseID: "b", Content: "boom", IsError: true}}},
		{Role: "assistant", Content: "again", ToolUse: []contracts.ToolCall{call("a", "Read", map[string]any{"file_path": "/abs/y.go"})}},
		{Role: "user", Content: "package y", Images: []string{"data:image/png;base64,AAAA"}, ToolResults: []contracts.ToolResult{{ToolUseID: "a", Content: "package y"}}},
		{Role: "assistant", ToolUse: []contracts.ToolCall{call("c", "Bash", map[string]any{"command": "sleep"})}},
	}})

	msgs := runServerWith(t, srv, []string{request(1, "session/load", map[string]any{"sessionId": "saved", "cwd": cwd, "mcpServers": []any{}})})
	if reply := replyTo(t, msgs, 1); reply.Error != nil {
		t.Fatalf("load: %+v", reply.Error)
	}
	var got []string
	for _, u := range updates(t, msgs) {
		if u["sessionUpdate"] != "tool_call" {
			got = append(got, u["sessionUpdate"].(string)+" "+textOf(u))
			continue
		}
		output := u["content"].([]any)[0].(map[string]any)["content"].(map[string]any)["text"].(string)
		line := []string{u["toolCallId"].(string), u["status"].(string), u["_meta"].(map[string]any)["tool_name"].(string), output}
		if locations, ok := u["locations"].([]any); ok {
			line = append(line, locations[0].(map[string]any)["path"].(string))
		}
		got = append(got, strings.Join(line, " | "))
	}
	want := []string{ // the usage comes after the reply
		"user_message_chunk fix it",
		"a | completed | Read | package x | " + filepath.Join(cwd, "x.go"),
		"b | failed | Bash | boom",
		"agent_message_chunk again",
		"a#2 | completed | Read | package y | /abs/y.go",
		"c | failed | Bash | No result was recorded: the turn was interrupted.",
		"usage_update ",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("replay:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if runs.Load() != 0 {
		t.Fatalf("replaying ran %d tools", runs.Load())
	}
	for _, m := range msgs {
		if strings.Contains(string(m.Params), secret) {
			t.Fatalf("a secret was replayed: %s", m.Params)
		}
	}
}

func TestToolPathIsAbsolute(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	for _, tc := range []struct{ kind, path, want string }{
		{"read", "a.go", "/work/a.go"},
		{"edit", "/abs/a.go", "/abs/a.go"},
		{"edit", "~/proj/a.go", "/home/me/proj/a.go"},
		{"execute", "a.go", ""},
	} {
		if got := toolPath(tc.kind, "/work", map[string]any{"file_path": tc.path}); got != tc.want {
			t.Errorf("toolPath(%s, %s) = %q, want %q", tc.kind, tc.path, got, tc.want)
		}
	}
}

func TestResumeRestoresWithoutReplay(t *testing.T) {
	srv := durableServer(t, nil)
	cwd := t.TempDir()
	save(t, &session.Session{ID: "saved", CWD: cwd, Messages: []session.Message{{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi"}}})
	msgs := runServerWith(t, srv, []string{request(1, "session/resume", map[string]any{"sessionId": "saved", "cwd": cwd})})
	if got := updates(t, msgs); len(got) != 1 || got[0]["sessionUpdate"] != "usage_update" {
		t.Fatalf("resume sent %v, want only the usage", got)
	}
	var loaded LoadSessionResult
	if err := json.Unmarshal(replyTo(t, msgs, 1).Result, &loaded); err != nil || loaded.MessageCount != 2 {
		t.Fatalf("resume = %+v, %v", loaded, err)
	}
}

func TestLoadIncludesTheTurnACrashCutOff(t *testing.T) {
	srv := durableServer(t, nil)
	cwd := t.TempDir()
	save(t, &session.Session{ID: "crashed", CWD: cwd, Messages: []session.Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}}})
	wal, err := session.NewWAL("crashed")
	if err != nil {
		t.Fatal(err)
	}
	if err := wal.Append(session.Message{Role: "user", Content: "three"}); err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}

	msgs := runServerWith(t, srv, []string{request(1, "session/load", map[string]any{"sessionId": "crashed", "cwd": cwd, "mcpServers": []any{}})})
	if reply := replyTo(t, msgs, 1); reply.Error != nil {
		t.Fatalf("load: %+v", reply.Error)
	}
	var got []string
	for _, u := range updates(t, msgs) {
		if u["sessionUpdate"] != "usage_update" {
			got = append(got, textOf(u))
		}
	}
	if want := []string{"one", "two", "three"}; !slices.Equal(got, want) {
		t.Fatalf("replayed %q, want %q", got, want)
	}
}

// killTool copies the state folder the second time it runs. The copy is what is
// left if Reflect gets killed at that moment.
type killTool struct {
	state string
	runs  *atomic.Int32
}

func (killTool) Name() string               { return "LS" }
func (killTool) Description() string        { return "test tool" }
func (killTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (k killTool) Execute(context.Context, json.RawMessage) (string, error) {
	if k.runs.Add(1) == 2 {
		if err := os.CopyFS(k.state, os.DirFS(os.Getenv("REFLECT_STATE_DIR"))); err != nil {
			return "", err
		}
	}
	return "app.go", nil
}

func TestLoadIncludesTheTurnThatWasRunning(t *testing.T) {
	call := func(id string) []types.RelayStreamEvent {
		return []types.RelayStreamEvent{{Type: "tool_call", ToolCall: &types.ToolCall{ID: id, Name: "LS", Arguments: map[string]any{}}}, {Type: "done", StopReason: "tool_use"}}
	}
	client := &scriptedClient{turns: [][]types.RelayStreamEvent{call("a"), call("b"), {{Type: "content", Content: "There is one file."}, {Type: "done", StopReason: "end_turn"}}}}
	var runs atomic.Int32
	left := t.TempDir()
	srv := durableServer(t, client, killTool{left, &runs})
	build := srv.workspaceFactory
	srv.workspaceFactory = func(cwd string) (*engine.Session, error) {
		s, err := build(cwd)
		if err == nil {
			s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		}
		return s, err
	}
	cwd := t.TempDir()
	save(t, &session.Session{ID: "saved", CWD: cwd, Name: "Files", Messages: []session.Message{{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi"}}})
	load := request(1, "session/load", map[string]any{"sessionId": "saved", "cwd": cwd, "mcpServers": []any{}})
	msgs := runServerWith(t, srv, []string{load, request(2, "session/prompt", map[string]any{"sessionId": "saved", "prompt": []any{map[string]any{"type": "text", "text": "look around"}}})})
	if reply := replyTo(t, msgs, 2); reply.Error != nil || runs.Load() != 2 {
		t.Fatalf("prompt: %+v after %d tool runs", reply.Error, runs.Load())
	}
	if files, err := filepath.Glob(filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "sessions", "*.wal")); err != nil || len(files) > 0 {
		t.Errorf("left after the save: %v, %v", files, err)
	}

	srv = durableServer(t, client, killTool{left, &runs})
	t.Setenv("REFLECT_STATE_DIR", left)
	msgs = runServerWith(t, srv, []string{load})
	if reply := replyTo(t, msgs, 1); reply.Error != nil {
		t.Fatalf("load: %+v", reply.Error)
	}
	var got []string
	for _, u := range updates(t, msgs) {
		if u["sessionUpdate"] == "usage_update" {
			continue
		}
		line := fmt.Sprint(u["sessionUpdate"], " ", textOf(u))
		if id := u["toolCallId"]; id != nil {
			line = fmt.Sprint(u["sessionUpdate"], " ", id, " ", u["status"])
		}
		got = append(got, line)
	}
	want := []string{
		"user_message_chunk hello", "agent_message_chunk hi", "user_message_chunk look around",
		"tool_call a completed", "tool_call b failed",
	}
	if !slices.Equal(got, want) {
		t.Errorf("replayed %q, want %q", got, want)
	}
	if runs.Load() != 2 {
		t.Errorf("loading the session ran a tool again")
	}
}

// The client says where it shows the session. Working anywhere else would edit
// files the user isn't looking at.
func TestLoadWorksInTheFolderTheClientNames(t *testing.T) {
	srv := durableServer(t, nil)
	defer srv.teardown()
	old, next, third := t.TempDir(), resolved(t, t.TempDir()), resolved(t, t.TempDir())
	save(t, &session.Session{ID: "saved", CWD: old, Messages: []session.Message{{Role: "user", Content: "hello"}}})
	var out strings.Builder
	srv.w = &out
	for _, cwd := range []string{next, third} { // from disk, then already loaded
		srv.handleSessionLoad(rpcMessage{ID: mustRaw(1), Params: mustRaw(map[string]any{"sessionId": "saved", "cwd": cwd})})
		if got := srv.lookupSession("saved").sess.WorkingDir(); got != cwd {
			t.Fatalf("working in %s, want %s\n%s", got, cwd, out.String())
		}
	}
}

func TestListMatchesTheSpecAndTheFolder(t *testing.T) {
	srv := durableServer(t, nil)
	here, there := resolved(t, t.TempDir()), resolved(t, t.TempDir())
	save(t, &session.Session{ID: "one", CWD: here, Name: "Fix parser", Messages: []session.Message{{Role: "user", Content: "x"}}})
	save(t, &session.Session{ID: "two", CWD: there, Messages: []session.Message{{Role: "user", Content: "y"}}})
	msgs := runServerWith(t, srv, []string{
		request(1, "session/list", map[string]any{"cwd": here}),
		request(2, "session/list", map[string]any{}),
	})
	var filtered, all struct {
		Sessions []struct{ SessionID, CWD, Title, UpdatedAt string }
	}
	if err := json.Unmarshal(replyTo(t, msgs, 1).Result, &filtered); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(replyTo(t, msgs, 2).Result, &all); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Sessions) != 1 || len(all.Sessions) != 2 {
		t.Fatalf("filtered = %+v, all = %+v", filtered, all)
	}
	if s := filtered.Sessions[0]; s.SessionID != "one" || s.CWD != here || s.Title != "Fix parser" || s.UpdatedAt == "" {
		t.Fatalf("session = %+v", s)
	}
}

func TestNewAndLoadedSessionsOfferModes(t *testing.T) {
	msgs := runServer(t, testFactory, []string{
		request(1, "session/new", map[string]any{"cwd": "/", "mcpServers": []any{}}),
		request(2, "session/load", map[string]any{"sessionId": "sess_1"}),
	})
	for id := 1; id <= 2; id++ {
		var got struct {
			Modes struct {
				AvailableModes []struct{ ID, Name string }
				CurrentModeID  string
			}
		}
		if err := json.Unmarshal(replyTo(t, msgs, id).Result, &got); err != nil {
			t.Fatalf("request %d: %v", id, err)
		}
		if len(got.Modes.AvailableModes) != 3 || got.Modes.AvailableModes[0].Name != "Plan" || got.Modes.CurrentModeID == "" {
			t.Fatalf("request %d: modes = %+v", id, got.Modes)
		}
	}
}

func TestPromptTellsHowTheTurnEnded(t *testing.T) {
	text := types.RelayStreamEvent{Type: "content", Content: "partial"}
	call := []types.RelayStreamEvent{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: "a", Name: "Read", Arguments: map[string]any{"file_path": "x.go"}}},
		{Type: "done", StopReason: "tool_use"},
	}
	for _, tc := range []struct {
		name, want, failure string
		turn                []types.RelayStreamEvent
	}{
		{"complete", "end_turn", "", []types.RelayStreamEvent{text, {Type: "done", StopReason: "end_turn"}}},
		{"cut off", "max_tokens", "", []types.RelayStreamEvent{text, {Type: "done", StopReason: "length"}}},
		{"declined", "refusal", "", []types.RelayStreamEvent{text, {Type: "done", StopReason: "content_filter"}}},
		{"turn limit", "max_turn_requests", "", call},
		{"provider failure", "", "invalid api key", []types.RelayStreamEvent{text, {Type: "error", Error: "invalid api key"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs atomic.Int32
			client := &scriptedClient{turns: [][]types.RelayStreamEvent{tc.turn}}
			srv := NewServer(func() (*engine.Session, error) {
				s := engine.NewSession("test", "mock-model", "test", tool.NewRegistry(countingTool{"Read", &runs}))
				s.SetTestClient(client)
				return s, s.SetMaxTurns(1)
			})
			msgs := runServerWith(t, srv, []string{
				request(1, "session/new", map[string]any{}),
				request(2, "session/prompt", map[string]any{"sessionId": "sess_1", "prompt": []any{map[string]any{"type": "text", "text": "please refactor the parser module"}}}),
			})
			reply := replyTo(t, msgs, 2)
			if tc.failure != "" {
				if reply.Error == nil || !strings.Contains(reply.Error.Message, tc.failure) {
					t.Fatalf("reply = %s, %+v; want an error", reply.Result, reply.Error)
				}
				return
			}
			var got struct{ StopReason string }
			if err := json.Unmarshal(reply.Result, &got); err != nil || got.StopReason != tc.want {
				t.Fatalf("stopReason = %q, want %q (%+v)", got.StopReason, tc.want, reply.Error)
			}
		})
	}
}

func TestClientMCPServersJoinTheSession(t *testing.T) {
	var runs atomic.Int32
	srv := durableServer(t, nil, countingTool{"mcp__configured__x", &runs})
	defer srv.teardown()
	var loaded []MCPServer
	srv.SetMCPLoader(func(_ context.Context, server MCPServer) ([]tool.Tool, error) {
		if server.Name == "broken" {
			return nil, errors.New("exec: not found")
		}
		loaded = append(loaded, server)
		return []tool.Tool{countingTool{"mcp__" + server.Name + "__go", &runs}}, nil
	})
	var out strings.Builder
	srv.w = &out
	srv.handleSessionNew(rpcMessage{ID: mustRaw(1), Params: mustRaw(map[string]any{"cwd": t.TempDir(), "mcpServers": []any{
		map[string]any{"name": "good", "command": "srv", "args": []string{"-x"}, "env": []any{map[string]any{"name": "K", "value": "secret-value"}}},
		map[string]any{"name": "broken", "command": "nope", "args": []string{}, "env": []any{}},
		// Loading this would close the connection of the user's own server.
		map[string]any{"name": "configured", "command": "other", "args": []string{}, "env": []any{}},
		map[string]any{"type": "acp", "name": "odd"},
	}})})
	if len(loaded) != 1 || loaded[0].Command != "srv" || loaded[0].Args[0] != "-x" || loaded[0].Env["K"] != "secret-value" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if len(srv.order) != 1 {
		t.Fatalf("no session: %s", out.String())
	}
	registry := srv.lookupSession(srv.order[0]).sess.Tools().Registry()
	if _, ok := registry.Get("mcp__good__go"); !ok {
		t.Fatal("the client's tool is not in the session")
	}
	for _, want := range []string{`\"broken\" is not available: exec: not found`, `\"configured\" is not available`, `\"odd\" is not available`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the user is not told %s\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "secret-value") {
		t.Error("an env value was shown")
	}
}

// A folder nobody has trusted yet opens like any other. When that turns off
// something the project has, the user learns what and how to turn it on.
func TestSessionInAnUntrustedFolderNamesWhatIsOff(t *testing.T) {
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvFolderTrust, true)
	plain, automated := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(automated, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(automated, ".claude", "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, client := range map[string]string{"notices": `{"session":{"notices":{}}}`, "messages": `{}`} {
		t.Run(name, func(t *testing.T) {
			srv := durableServer(t, nil)
			defer srv.teardown()
			var out strings.Builder
			srv.w = &out
			srv.handleInitialize(rpcMessage{ID: mustRaw(1), Params: mustRaw(map[string]any{"protocolVersion": 1, "clientCapabilities": json.RawMessage(client)})})
			out.Reset()
			srv.handleSessionNew(rpcMessage{ID: mustRaw(2), Params: mustRaw(map[string]any{"cwd": plain})})
			if len(srv.order) != 1 || strings.Contains(out.String(), "trust") {
				t.Fatalf("an ordinary folder: %s", out.String())
			}
			out.Reset()
			srv.handleSessionNew(rpcMessage{ID: mustRaw(3), Params: mustRaw(map[string]any{"cwd": automated})})
			if len(srv.order) != 2 {
				t.Fatalf("no session: %s", out.String())
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			var last struct {
				Params struct {
					Update struct {
						SessionUpdate, Severity, Title, Description string
						Content                                     struct{ Text string }
					}
				}
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
				t.Fatal(err)
			}
			update := last.Params.Update
			kind, text := "notice", update.Description
			if name == "messages" {
				kind, text = "agent_message_chunk", update.Content.Text
			}
			if update.SessionUpdate != kind || !strings.Contains(text, ".claude/settings.json") || !strings.Contains(text, "reflect trust add "+automated) {
				t.Fatalf("the user is told %+v", update)
			}
		})
	}
}
