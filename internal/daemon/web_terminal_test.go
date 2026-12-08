package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/terminal"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestBrowserTerminalTranscriptOwnedReadOnlyAndNonConsuming(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "")
	const owner = "owned-terminal-session"
	const other = "separate-session"
	enabled := true
	s := New(Config{APIKey: "private", BrowserPairingCode: "pair", BrowserTerminalAccess: func() bool { return enabled }}, nil)
	defer s.Stop(context.Background())
	for _, id := range []string{owner, other} {
		if err := session.Save(&session.Session{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	reg := tool.NewRegistry(tool.TerminalCreateTool{}, tool.TerminalListTool{}, tool.TerminalReadTool{}, tool.TerminalSendTool{}, tool.TerminalKillTool{}, tool.TerminalResizeTool{})
	makeSession := func(id string) *engine.Session {
		e := engine.NewSessionWithClient(engine.NewMockClientForTest(), "test", "test", "", reg, false)
		e.SetPersistID(id)
		e.SetWorkingDir(t.TempDir())
		e.Tools().SetTerminalStore(s.browserTerminals)
		e.PermSvc().SetAutonomy(safety.AutonomyFull)
		e.SetPermissionFn(func(p safety.PermissionRequest) { p.Response <- true })
		return e
	}
	a, b := makeSession(owner), makeSession(other)
	const name = "private-command-name"
	// A short, explicitly authorized local tool call. Its output contains
	// markup, Unicode, terminal color, and OSC data that must remain inert.
	out, failed := a.Tools().ExecuteRegistered(t.Context(), types.ToolCall{ID: "create", Name: "TerminalCreate", Arguments: map[string]any{"command": `printf '\033[31m<tag> 雪\033[0m\n'; : private-command-name`}}, make(chan engine.StreamEvent, 32))
	if failed {
		t.Fatal("create fixture", out)
	}
	var created struct {
		ID    string `json:"terminal_id"`
		Owner string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Owner != owner || created.ID == "" {
		t.Fatal("terminal missing runtime ownership", out, err)
	}
	base := "/web/sessions/" + owner + "/terminals"
	path := base + "/" + created.ID
	if r := browserRequest(s, "GET", base, "", "", ""); r.Code != 401 {
		t.Fatal("unpaired list", r.Code)
	}
	if r := browserRequest(s, "GET", path, "", "", ""); r.Code != 401 {
		t.Fatal("unpaired transcript", r.Code)
	}
	if r := browserRequest(s, "GET", base, s.apiKey, "", ""); r.Code != 200 || !strings.Contains(r.Body.String(), created.ID) || strings.Contains(r.Body.String(), name) || strings.Contains(r.Body.String(), a.WorkingDir()) {
		t.Fatalf("list metadata %d %s", r.Code, r.Body)
	}
	if r := browserRequest(s, "GET", "/web/sessions/"+other+"/terminals", s.apiKey, "", ""); r.Code != 200 || strings.Contains(r.Body.String(), created.ID) {
		t.Fatal("cross-session list", r.Body)
	}
	if r := browserRequest(s, "GET", "/web/sessions/"+other+"/terminals/"+created.ID, s.apiKey, "", ""); r.Code != 404 {
		t.Fatal("cross-session transcript", r.Code)
	}
	if r := browserRequest(s, "GET", "/web/sessions/does-not-exist/terminals", s.apiKey, "", ""); r.Code != 404 {
		t.Fatal(r.Code)
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if r := browserRequest(s, method, path, s.apiKey, testWebOrigin, `{"input":"anything"}`); r.Code != 405 {
			t.Fatal("mutable terminal endpoint", method, r.Code)
		}
	}
	view := struct {
		Output string
		Limit  int
	}{}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r := browserRequest(s, "GET", path, s.apiKey, "", "")
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil {
			t.Fatal(r.Code, r.Body)
		}
		if strings.Contains(view.Output, "雪") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if view.Output != "<tag> 雪\n" || view.Limit != terminal.DefaultReadCap {
		t.Fatalf("transcript %q, limit %d", view.Output, view.Limit)
	}
	native, err := s.browserTerminals.Get(owner, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	chunk, _, err := native.Read(1024, 0)
	if err != nil || !strings.Contains(chunk, "雪") {
		t.Fatalf("browser consumed model output %q: %v", chunk, err)
	}
	if again := browserRequest(s, "GET", path, s.apiKey, "", ""); !strings.Contains(again.Body.String(), "雪") {
		t.Fatal("native read consumed browser history")
	}
	if _, err := s.browserTerminals.Get("", created.ID); !errors.Is(err, terminal.ErrUnauthorizedSession) || len(s.browserTerminals.List("")) != 0 {
		t.Fatal("blank terminal owner was accepted")
	}
	for _, n := range []string{"TerminalCreate", "TerminalSend", "TerminalRead", "TerminalList", "TerminalResize", "TerminalKill"} {
		args := map[string]any{"session_id": owner}
		if n != "TerminalCreate" && n != "TerminalList" {
			args["terminal_id"] = created.ID
		}
		switch n {
		case "TerminalSend":
			args["input"] = "x"
		case "TerminalResize":
			args["rows"] = 23
			args["cols"] = 42
		}
		out, failed := b.Tools().ExecuteRegistered(t.Context(), types.ToolCall{ID: "spoof", Name: n, Arguments: args}, make(chan engine.StreamEvent, 32))
		if !failed || !strings.Contains(out, "unauthorized") {
			t.Fatalf("%s accepted spoofed owner or failed for another reason: %s", n, out)
		}
	}
	enabled = false
	if r := browserRequest(s, "GET", path, s.apiKey, "", ""); r.Code != 403 {
		t.Fatal("profile allowed disabled terminal", r.Code)
	}
	if r := browserRequest(s, "GET", base, s.apiKey, "", ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"enabled":false`) || strings.Contains(r.Body.String(), created.ID) {
		t.Fatal("profile disclosed terminal list")
	}
	_ = s.Stop(context.Background())
	if _, err := s.browserTerminals.Create(t.Context(), owner, "", "true", 24, 80); !errors.Is(err, terminal.ErrTerminalClosed) {
		t.Fatal("store accepted a terminal after shutdown", err)
	}
}

func TestBrowserTerminalPlainText(t *testing.T) {
	if got := plainTerminalOutput("A\x1b]8;;https://example.com\x07link\x1b]8;;\x07\r\n\x00\u202e✓"); got != "Alink\n✓" {
		t.Fatalf("unsafe controls: %q", got)
	}
	if got := plainTerminalOutput(string([]byte{0xff})); got != "�" {
		t.Fatalf("broken UTF-8 %q", got)
	}
}

type browserTerminalModel struct {
	engine.ChatClient
	requested bool
}

func (m *browserTerminalModel) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	if m.requested {
		return m.ChatClient.StreamChatContinue(ctx, messages, opts, cfg)
	}
	m.requested = true
	events := make(chan types.RelayStreamEvent, 2)
	events <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{ID: "approved-terminal", Name: "TerminalCreate", Arguments: map[string]any{"command": "echo approved-terminal-output"}}}
	events <- types.RelayStreamEvent{Type: "done", StopReason: "tool_use"}
	close(events)
	return &types.StreamResult{Events: events}, nil
}

func TestBrowserTerminalChatApprovalAndDeletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "")
	workspace := t.TempDir()
	reg := tool.NewRegistry(tool.TerminalCreateTool{})
	s := New(Config{APIKey: "private", BrowserPairingCode: "pair", BrowserTerminalAccess: func() bool { return true }}, func(ChatRequest) (*engine.Session, error) {
		e := engine.NewSessionWithClient(&browserTerminalModel{ChatClient: engine.NewMockClientForTest()}, "test", "test", "", reg, false)
		e.SetWorkingDir(workspace)
		return e, nil
	})
	defer s.Stop(context.Background())
	for _, allow := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		r := httptest.NewRequestWithContext(ctx, "POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"prompt":"Open a terminal for this project and verify its output."}`))
		r.Header.Set("Authorization", "Bearer "+s.apiKey)
		r.Header.Set("Accept", "text/event-stream")
		r.Header.Set("X-Reflect-Interactive", "1")
		approved := false
		w := &respondingBrowser{ResponseRecorder: httptest.NewRecorder(), onPrompt: func(p browserPrompt) {
			if p.Permission == nil || p.Permission.ToolName != "TerminalCreate" {
				t.Fatalf("unexpected authority prompt: %+v", p)
			}
			approved = true
			res := browserRequest(s, "POST", "/web/sessions/"+p.SessionID+"/interactions/"+p.ID, s.apiKey, testWebOrigin, fmt.Sprintf(`{"allow":%t}`, allow))
			if res.Code != 204 {
				t.Fatal(res.Code, res.Body)
			}
		}}
		s.server.Handler.ServeHTTP(w, r)
		cancel()
		id := w.Header().Get("X-Reflect-Session-ID")
		if !approved || id == "" || w.Code != 200 {
			t.Fatalf("missing permission callback: %d %s", w.Code, w.Body)
		}
		terms := s.browserTerminals.List(id)
		if !allow {
			if len(terms) != 0 {
				t.Fatal("denied generation created a PTY")
			}
			continue
		}
		if len(terms) != 1 || terms[0].CWD != workspace {
			t.Fatalf("session/registry binding lost: %+v", terms)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			res := browserRequest(s, "GET", "/web/sessions/"+id+"/terminals/"+terms[0].ID, s.apiKey, "", "")
			if res.Code == 200 && strings.Contains(res.Body.String(), "approved-terminal-output") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(res.Code, res.Body)
			}
			time.Sleep(time.Millisecond)
		}
		// Cancel a real continuation while it waits for approval. The
		// previous turn's PTY gets removed before another turn can start.
		cancelCtx, end := context.WithTimeout(t.Context(), 4*time.Second)
		r = httptest.NewRequestWithContext(cancelCtx, "POST", testWebOrigin+"/v1/chat", strings.NewReader(fmt.Sprintf(`{"session_id":"%s","prompt":"Open a second terminal for this project."}`, id)))
		r.Header.Set("Authorization", "Bearer "+s.apiKey)
		r.Header.Set("Accept", "text/event-stream")
		r.Header.Set("X-Reflect-Interactive", "1")
		stopped := false
		w = &respondingBrowser{ResponseRecorder: httptest.NewRecorder(), onPrompt: func(p browserPrompt) {
			res := browserRequest(s, "POST", "/v1/cancel", s.apiKey, testWebOrigin, fmt.Sprintf(`{"session_id":"%s"}`, id))
			if res.Code != 200 {
				t.Fatal(res.Code, res.Body)
			}
			stopped = true
		}}
		s.server.Handler.ServeHTTP(w, r)
		end()
		if !stopped || len(s.browserTerminals.List(id)) != 0 {
			t.Fatal("cancelled turn retained terminals")
		}
		// Recreate a harmless finished PTY to exercise session deletion.
		if _, err := s.browserTerminals.Create(t.Context(), id, workspace, "true", 24, 80); err != nil {
			t.Fatal(err)
		}
		if res := browserRequest(s, "DELETE", "/v1/sessions/"+id, s.apiKey, testWebOrigin, ""); res.Code != 204 {
			t.Fatal(res.Code, res.Body)
		}
		if len(s.browserTerminals.List(id)) != 0 {
			t.Fatal("deleting a saved session retained its terminal")
		}
	}
}
