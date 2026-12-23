package daemon

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/acp"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestChatRestoresDurableAuthorityAndRevision(t *testing.T) {
	for _, backend := range []string{"sqlite", "generations"} {
		for _, mode := range []string{"review", "plan"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				t.Setenv("REFLECT_STATE_DIR", t.TempDir())
				t.Setenv("REFLECT_SESSION_BACKEND", backend)
				record := &session.Session{
					ID: "acp-child", ParentSessionID: "acp-parent", DelegationDepth: 2,
					Model: "test-model", Agent: "reviewer", Name: "Existing title",
					WorkMode: "act", Spend: session.Spend{SpentUSD: 1.25}, Fence: "abc", CreatedAt: time.Unix(120, 0), CWD: t.TempDir(),
					Messages: []session.Message{{Role: "user", Content: "prior ACP turn"}},
				}
				if err := session.Save(record); err != nil {
					t.Fatal(err)
				}
				editor := acp.NewWorkspaceServer(func(cwd string) (*engine.Session, error) {
					sess, err := daemonTestSessionFactory(nil)(ChatRequest{Model: record.Model})
					if err == nil {
						sess.SetWorkingDir(cwd)
					}
					return sess, err
				})
				var replies bytes.Buffer
				requests := strings.Join([]string{
					`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":"acp-child"}}`,
					`{"jsonrpc":"2.0","id":2,"method":"session/setMode","params":{"sessionId":"acp-child","mode":"` + mode + `"}}`,
					`{"jsonrpc":"2.0","id":3,"method":"session/close","params":{"sessionId":"acp-child"}}`,
				}, "\n")
				if err := editor.Serve(t.Context(), strings.NewReader(requests), &replies); err != nil ||
					strings.Contains(replies.String(), `"error"`) || !strings.Contains(replies.String(), `"workMode":"`+mode+`"`) {
					t.Fatalf("ACP mode change: %v %s", err, &replies)
				}
				source, err := session.Load(record.ID)
				if err != nil || source.WorkMode != mode {
					t.Fatalf("ACP source record: %+v %v", source, err)
				}
				var live *engine.Session
				s := New(Config{APIKey: "key", BrowserPairingCode: "pair"}, func(req ChatRequest) (*engine.Session, error) {
					var err error
					live, err = daemonTestSessionFactory(nil)(req)
					return live, err
				})
				defer s.Stop(context.Background())

				revision := source.StoredRevision()
				for i, accept := range []string{"text/event-stream", "application/json"} {
					req := httptest.NewRequest("POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"session_id":"acp-child","prompt":"continue the review"}`))
					req.Header.Set("Authorization", "Bearer key")
					req.Header.Set("Accept", accept)
					req.Header.Set("Origin", testWebOrigin)
					req.Header.Set("X-Reflect-Interactive", "1")
					resp := httptest.NewRecorder()
					s.server.Handler.ServeHTTP(resp, req)
					if resp.Code != 200 || resp.Header().Get("X-Reflect-Session-ID") != record.ID ||
						(i == 0 && !strings.Contains(resp.Body.String(), "event: done")) {
						t.Fatalf("turn %d HTTP %d %s", i, resp.Code, resp.Body)
					}
					if live.Persistence().PersistID() != record.ID || live.WorkMode() != engine.WorkMode(mode) ||
						!live.Tools().ReadOnlyBash() || live.Spend().SpentUSD < 1.25 {
						t.Fatalf("engine state: id %q, mode %q, read-only %v, spent %v", live.Persistence().PersistID(), live.WorkMode(), live.Tools().ReadOnlyBash(), live.Spend().SpentUSD)
					}
					got, err := session.Load(record.ID)
					if err != nil {
						t.Fatal(err)
					}
					if got.StoredRevision() == "" || got.StoredRevision() == revision || got.WorkMode != mode ||
						got.ParentSessionID != record.ParentSessionID || got.DelegationDepth != 2 || got.Fence != record.Fence ||
						got.Agent != record.Agent || got.Name != record.Name || !got.CreatedAt.Equal(record.CreatedAt) ||
						got.SpentUSD < 1.25 || len(got.Messages) != 3+2*i || got.Messages[0].Content != "prior ACP turn" {
						t.Fatalf("turn %d durable state: %+v", i, got)
					}
					revision = got.StoredRevision()
				}
			})
		}
	}
}

type competingStreamWriter struct {
	*httptest.ResponseRecorder
	update func(id string)
}

func (w *competingStreamWriter) Write(b []byte) (int, error) {
	// The stream has exposed its durable ID. Another frontend commits before
	// the closing snapshot, as it could between browser chunks on a real host.
	if w.update != nil {
		w.update(w.Header().Get("X-Reflect-Session-ID"))
		w.update = nil
	}
	return w.ResponseRecorder.Write(b)
}

func TestChatReportsAnotherFrontendWrite(t *testing.T) {
	for _, backend := range []string{"sqlite", "generations"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_SESSION_BACKEND", backend)
			var id, revision string
			update := func(sessionID string) {
				t.Helper()
				current, err := session.Load(sessionID)
				if err != nil {
					t.Fatal(err)
				}
				current.Name = "renamed by another frontend"
				current.WorkMode = "review"
				if err := session.Save(current); err != nil {
					t.Fatal(err)
				}
				id, revision = sessionID, current.StoredRevision()
			}

			var duringFactory bool
			s := New(Config{APIKey: "key", BrowserPairingCode: "pair"}, func(req ChatRequest) (*engine.Session, error) {
				if duringFactory {
					update(req.SessionID)
				}
				return daemonTestSessionFactory(nil)(req)
			})
			defer s.Stop(context.Background())
			req := httptest.NewRequest("POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"prompt":"first turn"}`))
			req.Header.Set("Authorization", "Bearer key")
			req.Header.Set("Accept", "text/event-stream")
			stream := &competingStreamWriter{ResponseRecorder: httptest.NewRecorder(), update: update}
			s.server.Handler.ServeHTTP(stream, req)
			if id == "" || !strings.Contains(stream.Body.String(), "event: error\ndata: session changed during this turn") ||
				strings.Contains(stream.Body.String(), "event: done") {
				t.Fatalf("first stream did not detect a competing writer: %s", stream.Body)
			}
			got, err := session.Load(id)
			if err != nil || got.WorkMode != "review" || got.StoredRevision() != revision {
				t.Fatalf("competing stream revision lost: %+v %v", got, err)
			}

			duringFactory = true
			req = httptest.NewRequest("POST", testWebOrigin+"/v1/chat", strings.NewReader(`{"session_id":"`+id+`","prompt":"next turn"}`))
			req.Header.Set("Authorization", "Bearer key")
			resp := httptest.NewRecorder()
			s.server.Handler.ServeHTTP(resp, req)
			if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "session_write_conflict") {
				t.Fatalf("conflicting JSON turn: %d %s", resp.Code, resp.Body)
			}
			if got, err = session.Load(id); err != nil || got.Name != "renamed by another frontend" || got.StoredRevision() != revision {
				t.Fatalf("competing JSON revision lost: %+v %v", got, err)
			}
		})
	}
}

func TestChatRejectsUnknownSavedWorkMode(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	record := &session.Session{ID: "future", WorkMode: "future-mode"}
	if err := session.Save(record); err != nil {
		t.Fatal(err)
	}
	s := New(Config{APIKey: "key", BrowserPairingCode: "pair"}, daemonTestSessionFactory(nil))
	defer s.Stop(context.Background())
	resp := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"session_id":"future","prompt":"continue"}`)
	if resp.Code != http.StatusInternalServerError || !strings.Contains(resp.Body.String(), "session_load_failed") {
		t.Fatalf("unexpected response for unknown mode: %d %s", resp.Code, resp.Body)
	}
	got, err := session.Load(record.ID)
	if err != nil || got.WorkMode != record.WorkMode || len(got.Messages) != 0 {
		t.Fatalf("invalid continuation changed the stored session: %+v %v", got, err)
	}
	lock, err := session.AcquireLock(record.ID)
	if err != nil {
		t.Fatalf("failed continuation kept its lock: %v", err)
	}
	lock.Release()
}

func TestChatWaitsForACPToReleaseJSONLSession(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	editor := acp.NewWorkspaceServer(func(cwd string) (*engine.Session, error) {
		sess, err := daemonTestSessionFactory(nil)(ChatRequest{})
		if err == nil {
			sess.SetWorkingDir(cwd)
		}
		return sess, err
	})
	editorSide, clientSide := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- editor.Serve(ctx, editorSide, editorSide) }()
	defer func() {
		_ = clientSide.Close()
		_ = editorSide.Close()
		<-done
	}()
	client, err := acp.Connect(ctx, clientSide, clientSide)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	id, err := client.NewSession(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(storage.SessionsDir(), id+".jsonl")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	factoryCalls := 0
	s := New(Config{APIKey: "key", BrowserPairingCode: "pair"}, func(r ChatRequest) (*engine.Session, error) {
		factoryCalls++
		return daemonTestSessionFactory(nil)(r)
	})
	defer s.Stop(context.Background())
	chat := func() *httptest.ResponseRecorder {
		return browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"continue","session_id":"`+id+`"}`)
	}
	blocked := chat()
	if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), "session_locked") ||
		strings.Contains(blocked.Header().Get("Content-Type"), "event-stream") || factoryCalls != 0 {
		t.Fatalf("in-use session entered browser turn: %d %s", blocked.Code, blocked.Body)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatalf("blocked continuation modified live ACP session: %v", err)
	}
	if err := client.ReleaseSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	completed := chat()
	if completed.Code != http.StatusOK || !strings.Contains(completed.Body.String(), "event: done") || factoryCalls != 1 {
		t.Fatalf("released session failed to continue: %d %s", completed.Code, completed.Body)
	}
	if _, err := client.LoadSession(ctx, id); err != nil {
		t.Fatalf("browser kept its lock after streaming: %v", err)
	}
	unknown := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"continue","session_id":"missing"}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown session status %d", unknown.Code)
	}
	if _, err := os.Stat(filepath.Join(storage.SessionsDir(), "missing.lock")); !os.IsNotExist(err) {
		t.Fatalf("unknown continuation left a lock file: %v", err)
	}
}

func TestBrowserCapsInheritedAutonomy(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	for _, tc := range []struct {
		name               string
		initial, cap, want safety.AutonomyLevel
		explicit           bool
		request            string
		status             int
	}{
		{"inherited-yolo", safety.AutonomyYOLO, 0, DefaultMaxAutonomy, false, "", 200},
		{"keep-basic", safety.AutonomyBasic, 0, safety.AutonomyBasic, false, "", 200},
		{"explicit-supervised", safety.AutonomyYOLO, 0, safety.AutonomySupervised, true, "", 200},
		{"explicit-request", safety.AutonomyYOLO, safety.AutonomyBasic, safety.AutonomyBasic, true, "basic", 200},
		{"above-ceiling", safety.AutonomyBasic, safety.AutonomyBasic, safety.AutonomyBasic, true, "full", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var live *engine.Session
			s := New(Config{APIKey: "key", BrowserPairingCode: "pair", MaxAutonomy: tc.cap, MaxAutonomySet: tc.explicit}, func(req ChatRequest) (*engine.Session, error) {
				var err error
				live, err = daemonTestSessionFactory(nil)(req)
				if err == nil {
					live.PermSvc().SetAutonomy(tc.initial)
					live.PermSvc().ApplyAutonomyOverrides(map[string]bool{"auto_execute_bash": true, "auto_network": false})
				}
				return live, err
			})
			defer s.Stop(context.Background())
			resp := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"hello", "autonomy":"`+tc.request+`"}`)
			if resp.Code != tc.status || live.PermSvc().RuntimeState().Autonomy != tc.want {
				t.Fatalf("status %d effective tier %v, expected %d / %v", resp.Code, live.PermSvc().RuntimeState().Autonomy, tc.status, tc.want)
			}
			if resp.Code == http.StatusOK {
				profile := live.PermSvc().AutonomyProfile()
				if profile.AutoExecuteBash || profile.AutoNetwork {
					t.Fatalf("unexpected per-operation grants after applying the cap: %+v", profile)
				}
			}
		})
	}
}

func TestChatRejectsPinnedSSHWorkspace(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	record := &session.Session{ID: "remote-web", RemoteWorkspace: &session.WorkspaceIdentity{Host: "trusted", Root: "server-attested"}, Messages: []session.Message{{Role: "user", Content: "remote turn"}}}
	if err := session.Save(record); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{}, func(ChatRequest) (*engine.Session, error) {
		t.Fatal("local engine opened before SSH workspace validation")
		return nil, nil
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat", strings.NewReader(`{"prompt":"continue","session_id":"remote-web"}`))
	resp := httptest.NewRecorder()
	srv.handleChat(resp, req)
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "session_workspace_mismatch") {
		t.Fatalf("response %d: %s", resp.Code, resp.Body.String())
	}
	lease, err := session.AcquireLock(record.ID)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
}
