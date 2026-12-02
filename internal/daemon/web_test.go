package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/session"
)

func TestBrowserPluginInventoryAuthentication(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	var reads int
	s := New(Config{APIKey: "private", BrowserPairingCode: "one-time", BrowserPlugins: func() (BrowserInventory, error) {
		reads++
		return BrowserInventory{Profile: "default", Packages: []plugin.WebPackage{{Name: "review", Cards: []plugin.WebCard{{Title: "<script>", Body: "plain text"}}}}}, nil
	}}, nil)
	defer s.Stop(context.Background())
	if resp := browserRequest(s, "GET", "/web/plugins", "", "", ""); resp.Code != 401 || reads != 0 {
		t.Fatal("unauthenticated inventory access")
	}
	resp := browserRequest(s, "GET", "/web/plugins", s.apiKey, "", "")
	if resp.Code != 200 || reads != 1 || !strings.Contains(resp.Body.String(), "plain text") || strings.Contains(resp.Body.String(), "<script>") || !strings.Contains(resp.Body.String(), `\u003cscript\u003e`) {
		t.Fatalf("inventory response: %d %s", resp.Code, resp.Body)
	}
	if resp := browserRequest(s, "POST", "/web/plugins", s.apiKey, "", "{}"); resp.Code != 405 {
		t.Fatalf("write attempt: %d", resp.Code)
	}
}

const testWebOrigin = "http://127.0.0.1:4321"

func browserRequest(s *Server, method, path, token, origin, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testWebOrigin+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if path == "/v1/chat" {
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(rec, req)
	return rec
}

func TestBrowserPairingAndAssets(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	s := New(Config{APIKey: "private-browser-key", BrowserPairingCode: "single-use-code"}, nil)
	defer s.Stop(context.Background())
	for _, path := range []string{"/", "/web/chat.js", "/web/chat.css"} {
		resp := browserRequest(s, "GET", path, "", "", "")
		if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), s.apiKey) ||
			resp.Header().Get("Cache-Control") != "no-store" || !strings.Contains(resp.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
			t.Fatalf("asset %s: status %d headers %+v", path, resp.Code, resp.Header())
		}
	}
	if resp := browserRequest(s, "GET", "/v1/sessions?scope=saved", "", "", ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("history without authentication: %d", resp.Code)
	}
	if resp := browserRequest(s, "POST", "/web/pair", "single-use-code", "https://example.org", ""); resp.Code != http.StatusForbidden {
		t.Fatalf("cross-origin pairing: %d", resp.Code)
	}
	resp := browserRequest(s, "POST", "/web/pair", "single-use-code", testWebOrigin, "")
	var paired struct{ Key string }
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &paired) != nil || paired.Key != s.apiKey {
		t.Fatal("same-origin pairing failed")
	}
	if resp := browserRequest(s, "POST", "/web/pair", "single-use-code", testWebOrigin, ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("pairing code replay: %d", resp.Code)
	}
	req := httptest.NewRequest("GET", "http://example.org:4321/", nil)
	rec := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback hostname: %d", rec.Code)
	}
}

func TestBrowserHistoryAndContinuation(t *testing.T) {
	saveTestSession(t, "older-chat", []session.Message{{Role: "user", Content: "earlier prompt"}})
	s := New(Config{APIKey: "browser-key", BrowserPairingCode: "one-use"}, daemonTestSessionFactory(nil))
	defer s.Stop(context.Background())
	list := browserRequest(s, "GET", "/v1/sessions?scope=saved", s.apiKey, "", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "older-chat") ||
		strings.Contains(list.Body.String(), "older-chat.json") {
		t.Fatalf("history: %s", list.Body)
	}
	active := browserRequest(s, "GET", "/v1/sessions", s.apiKey, "", "")
	if strings.TrimSpace(active.Body.String()) != "[]" {
		t.Fatalf("active sessions at startup: %s", active.Body)
	}
	first := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"new browser session"}`)
	id := first.Header().Get("X-Reflect-Session-ID")
	if first.Code != http.StatusOK || id == "" || !strings.Contains(first.Body.String(), "event: done") {
		t.Fatalf("streaming chat: %d %s", first.Code, first.Body)
	}
	continued := browserRequest(s, "POST", "/v1/chat", s.apiKey, testWebOrigin, `{"prompt":"second message","session_id":"`+id+`"}`)
	if continued.Code != http.StatusOK || continued.Header().Get("X-Reflect-Session-ID") != id {
		t.Fatalf("continuation: %d %s", continued.Code, continued.Body)
	}
	msgs := browserRequest(s, "GET", "/v1/sessions/"+id+"/messages", s.apiKey, "", "")
	if !strings.Contains(msgs.Body.String(), "new browser session") || !strings.Contains(msgs.Body.String(), "second message") {
		t.Fatalf("conversation: %s", msgs.Body)
	}
}

func TestBrowserRequiresLoopbackAndAuthentication(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	for _, cfg := range []Config{
		{BrowserPairingCode: "one-use"},
		{Host: "0.0.0.0", APIKey: "browser-key", BrowserPairingCode: "one-use"},
	} {
		s := New(cfg, nil)
		if err := s.validateAuthConfig(); err == nil {
			t.Error("unsafe browser configuration accepted")
		}
		_ = s.Stop(context.Background())
	}
}
