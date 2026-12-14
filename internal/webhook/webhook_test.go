package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/superagent"
)

func signGitHubBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestGitHubWebhookHandler_SignatureReplayAndSuperagent(t *testing.T) {
	eng := superagent.NewEngine(superagent.Policy{
		AllowedActors: map[string]bool{"maintainer": true},
		AcceptMode:    superagent.ModeActive,
	})
	const secret = "top-secret-webhook-key"
	h := GitHubHandler(Config{
		Secret: secret,
		Engine: eng,
	})

	payload := []byte(`{"sender":{"login":"maintainer"},"repository":{"full_name":"org/repo"},"issue":{"number":12,"title":"Bug"},"comment":{"body":"@reflect please investigate"}}`)

	// Invalid signature -> 401
	badReq := httptest.NewRequest(http.MethodPost, "/v1/webhooks/trigger", bytes.NewReader(payload))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("X-GitHub-Delivery", "deliv-1")
	badReq.Header.Set("X-GitHub-Event", "issue_comment")
	badReq.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	badRec := httptest.NewRecorder()
	h(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on invalid HMAC, got %d", badRec.Code)
	}

	// Valid signature -> 202 + opens superagent ticket
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/trigger", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Delivery", "deliv-1")
	req.Header.Set("X-GitHub-Event", "issue_comment")
	req.Header.Set("X-Hub-Signature-256", signGitHubBody(secret, payload))
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on valid webhook, got %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["disposition"] != "accept" || out["ticket_id"] == "" {
		t.Fatalf("expected superagent ticket acceptance, got %+v", out)
	}

	// Replay with same delivery ID -> duplicate without second ticket
	req2 := httptest.NewRequest(http.MethodPost, "/v1/webhooks/trigger", bytes.NewReader(payload))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-GitHub-Delivery", "deliv-1")
	req2.Header.Set("X-GitHub-Event", "issue_comment")
	req2.Header.Set("X-Hub-Signature-256", signGitHubBody(secret, payload))
	rec2 := httptest.NewRecorder()
	h(rec2, req2)
	var out2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
	if out2["status"] != "duplicate" {
		t.Fatalf("expected replay duplicate status, got %+v", out2)
	}
}
