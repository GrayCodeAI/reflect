package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/superagent"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

func TestDaemon_SessionOutlineAndZIPExport(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	sess := &session.Session{
		ID:    "dsh-outline-1",
		Model: "claude-sonnet-4",
		Events: []eventlog.WireEvent{
			{Type: eventlog.TurnStart, Seq: 1, Data: json.RawMessage(`{"turn":1}`)},
			{Type: eventlog.UserMessage, Seq: 2, Data: json.RawMessage(`{"content":"Inspect auth module"}`)},
			{Type: eventlog.AssistantMsg, Seq: 3, Data: json.RawMessage(`{"content":"Auth module is verified."}`)},
			{Type: eventlog.TurnEnd, Seq: 4, Data: json.RawMessage(`{"turn":1}`)},
		},
		Messages: []session.Message{
			{Role: "user", Content: "Inspect auth module"},
			{Role: "assistant", Content: "Auth module is verified."},
		},
	}
	if err := session.Save(sess); err != nil {
		t.Fatal(err)
	}

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	// Outline endpoint
	resp, err := http.Get("http://" + addr + "/v1/sessions/dsh-outline-1/outline")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET outline status = %d", resp.StatusCode)
	}
	var snap eventlog.TurnOutlineSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if snap.Stats.Turns != 1 || snap.Turns[0].Prompt != "Inspect auth module" {
		t.Fatalf("unexpected outline: %+v", snap)
	}

	// ZIP Export endpoint
	expResp, err := http.Get("http://" + addr + "/v1/sessions/dsh-outline-1/export?format=zip")
	if err != nil {
		t.Fatal(err)
	}
	defer expResp.Body.Close()
	if expResp.StatusCode != http.StatusOK {
		t.Fatalf("GET export status = %d", expResp.StatusCode)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(expResp.Body)
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil || len(zr.File) < 2 {
		t.Fatalf("expected valid ZIP archive with >=2 files, err=%v count=%d", err, len(zr.File))
	}

	// Signed GitHub webhook trigger + attention queue endpoint
	const hookSecret = "daemon-hook-secret"
	srv.ConfigureWebhook(hookSecret, superagent.Policy{
		AllowedActors: map[string]bool{"maintainer": true},
		AcceptMode:    superagent.ModeActive,
	})
	hookBody := []byte(`{"sender":{"login":"maintainer"},"repository":{"full_name":"org/repo"},"issue":{"number":99,"title":"Check webhook"},"comment":{"body":"@reflect run"}}`)
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write(hookBody)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	wReq, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/webhooks/trigger", bytes.NewReader(hookBody))
	wReq.Header.Set("Content-Type", "application/json")
	wReq.Header.Set("X-GitHub-Delivery", "daemon-deliv-1")
	wReq.Header.Set("X-GitHub-Event", "issue_comment")
	wReq.Header.Set("X-Hub-Signature-256", sig)
	wResp, err := http.DefaultClient.Do(wReq)
	if err != nil {
		t.Fatal(err)
	}
	defer wResp.Body.Close()
	if wResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /v1/webhooks/trigger status = %d, want 202", wResp.StatusCode)
	}

	attResp, err := http.Get("http://" + addr + "/v1/superagent/attention")
	if err != nil {
		t.Fatal(err)
	}
	defer attResp.Body.Close()
	if attResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/superagent/attention status = %d, want 200", attResp.StatusCode)
	}

	// Verify embedded web UI wires the DSH outline, export, and attention controls.
	htmlBytes, err := browserFiles.ReadFile("web/index.html")
	if err != nil || !bytes.Contains(htmlBytes, []byte(`id="export-session"`)) {
		t.Fatalf("web/index.html missing export-session button: err=%v", err)
	}
	jsBytes, err := browserFiles.ReadFile("web/chat.js")
	if err != nil || !bytes.Contains(jsBytes, []byte("/outline")) || !bytes.Contains(jsBytes, []byte("/export")) || !bytes.Contains(jsBytes, []byte("/v1/superagent/attention")) {
		t.Fatalf("web/chat.js missing DSH mission control bindings: err=%v", err)
	}
}
