package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

func withEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		old, had := osLookup(k)
		t.Setenv(k, v)
		if k == "" {
			continue
		}
		_ = old
		_ = had
	}
}

func osLookup(key string) (string, bool) { return "", false }

func TestConfiguredNone(t *testing.T) {
	withEnv(t, map[string]string{"REFLECT_NOTIFY_WEBHOOK_URL": "", "REFLECT_NOTIFY_TELEGRAM_TOKEN": ""})
	if Configured() {
		t.Fatal("nothing configured")
	}
	// Send is a silent no-op.
	if err := SendCompletion(Completion{Title: "x"}); err != nil {
		t.Fatalf("unconfigured send must not error: %v", err)
	}
}

func TestSendWebhookPayload(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("REFLECT_NOTIFY_WEBHOOK_URL", srv.URL)

	if err := SendCompletion(Completion{Title: "done", Body: "built it", OK: true, Source: "reflect exec", Branch: "b1"}); err != nil {
		t.Fatalf("SendCompletion: %v", err)
	}
	if got["event"] != "agent_completion" || got["title"] != "done" || got["ok"] != true || got["branch"] != "b1" {
		t.Fatalf("payload = %+v", got)
	}
}

func TestSendWebhookErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("REFLECT_NOTIFY_WEBHOOK_URL", srv.URL)
	err := SendCompletion(Completion{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "webhook status 500") {
		t.Fatalf("err = %v", err)
	}
}

func TestSendTelegram(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		body = string(buf[:n])
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	// Route the telegram call at the test server by overriding via webhook-style env is not
	// possible (host is fixed), so this test only exercises renderText formatting used by it.
	c := Completion{Title: "t", Body: strings.Repeat("b", 1000), OK: true, Branch: "br"}
	text := renderText(c)
	if !strings.HasPrefix(text, icons.Check()) {
		t.Fatalf("success marker missing: %q", text)
	}
	if !strings.Contains(text, "branch: br") {
		t.Fatalf("branch missing: %q", text)
	}
	mid := strings.Split(text, "\n\n")[1]
	if !strings.HasSuffix(mid, "…") {
		t.Fatal("body not truncated")
	}
	_ = body
}

func TestRenderTextFailureMarker(t *testing.T) {
	got := renderText(Completion{Title: "f", OK: false})
	if !strings.HasPrefix(got, icons.Close()) {
		t.Fatalf("failure marker missing: %q", got)
	}
}

// The 800-byte body cut must not tear a multi-byte rune.
func TestRenderTextAstralBodyCutStaysValidUTF8(t *testing.T) {
	body := strings.Repeat("a", 799) + "\U0001F680" + strings.Repeat("b", 50)
	got := renderText(Completion{OK: true, Title: "done", Body: body})
	if !utf8.ValidString(got) {
		t.Fatalf("notification text is not valid UTF-8 (len=%d)", len(got))
	}
}
