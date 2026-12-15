// Package webhook implements verified inbound webhook ingestion (HMAC-SHA256
// signature verification, strict JSON/header validation, replay deduplication)
// and superagent trigger dispatch, ported from DeepSeek-Harness
// experimental/webhook and experimental/webhook-github.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/superagent"
)

const (
	DefaultMaxBodyBytes = 1 << 20 // 1 MiB
	DefaultReplayCap    = 4096
)

// ReplayCache tracks recently seen delivery IDs in FIFO insertion order.
type ReplayCache struct {
	mu    sync.Mutex
	cap   int
	order []string
	seen  map[string]bool
}

// NewReplayCache creates a bounded deduplication cache.
func NewReplayCache(capacity int) *ReplayCache {
	if capacity <= 0 {
		capacity = DefaultReplayCap
	}
	return &ReplayCache{
		cap:  capacity,
		seen: make(map[string]bool, min(capacity, 256)),
	}
}

// CheckAndMark returns true if deliveryID was already observed recently, and
// records it otherwise.
func (c *ReplayCache) CheckAndMark(deliveryID string) bool {
	if c == nil || deliveryID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[deliveryID] {
		return true
	}
	if len(c.order) >= c.cap {
		evict := c.order[0]
		copy(c.order, c.order[1:])
		c.order[len(c.order)-1] = deliveryID
		delete(c.seen, evict)
	} else {
		c.order = append(c.order, deliveryID)
	}
	c.seen[deliveryID] = true
	return false
}

// VerifiedDelivery represents a cryptographically verified webhook event.
type VerifiedDelivery struct {
	Kind       string         `json:"kind"`
	DeliveryID string         `json:"delivery_id"`
	Event      string         `json:"event"`
	Actor      string         `json:"actor,omitempty"`
	ThreadID   string         `json:"thread_id,omitempty"`
	BodyText   string         `json:"body_text,omitempty"`
	Payload    map[string]any `json:"payload"`
	ReceivedAt time.Time      `json:"received_at"`
}

// Config configures the GitHub HMAC webhook receiver.
type Config struct {
	Secret       string
	MaxBodyBytes int64
	Engine       *superagent.Engine
	OnDelivery   func(VerifiedDelivery)
	Replay       *ReplayCache
}

// VerifyGitHubSignature validates `X-Hub-Signature-256: sha256=<hex>` in constant time.
func VerifyGitHubSignature(secret string, body []byte, sigHeader string) bool {
	if secret == "" || !strings.HasPrefix(sigHeader, "sha256=") {
		return false
	}
	hexSig := strings.TrimPrefix(sigHeader, "sha256=")
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

// GitHubHandler verifies GitHub webhooks and dispatches them into Engine/OnDelivery.
func GitHubHandler(cfg Config) http.HandlerFunc {
	maxBytes := cfg.MaxBodyBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBodyBytes
	}
	replay := cfg.Replay
	if replay == nil {
		replay = NewReplayCache(DefaultReplayCap)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if cfg.Secret == "" {
			http.Error(w, "webhook secret unavailable", http.StatusServiceUnavailable)
			return
		}

		ct := r.Header.Get("Content-Type")
		mediaType, _, _ := mime.ParseMediaType(ct)
		if !strings.EqualFold(mediaType, "application/json") {
			http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
			return
		}

		sig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256"))
		deliveryID := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
		eventName := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
		if sig == "" || deliveryID == "" || eventName == "" {
			http.Error(w, "missing required GitHub webhook headers", http.StatusBadRequest)
			return
		}

		limited := io.LimitReader(r.Body, maxBytes+1)
		body, err := io.ReadAll(limited)
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if int64(len(body)) > maxBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}

		if !VerifyGitHubSignature(cfg.Secret, body, sig) {
			http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}

		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			http.Error(w, "body must be a valid JSON object", http.StatusBadRequest)
			return
		}

		if replay.CheckAndMark(deliveryID) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":      "duplicate",
				"delivery_id": deliveryID,
			})
			return
		}

		delivery := normalizeGitHubDelivery(deliveryID, eventName, payload)
		if cfg.OnDelivery != nil {
			cfg.OnDelivery(delivery)
		}

		resp := map[string]any{
			"status":      "accepted",
			"delivery_id": deliveryID,
			"event":       eventName,
		}
		if cfg.Engine != nil {
			outcome := cfg.Engine.Receive(superagent.Trigger{
				TriggerID:       fmt.Sprintf("github:%s", deliveryID),
				Source:          "github",
				ThreadID:        delivery.ThreadID,
				Actor:           delivery.Actor,
				Text:            delivery.BodyText,
				ExplicitMention: strings.Contains(strings.ToLower(delivery.BodyText), "@reflect"),
				ReceivedAt:      delivery.ReceivedAt,
			})
			resp["disposition"] = outcome.Decision
			if outcome.TicketID != "" {
				resp["ticket_id"] = outcome.TicketID
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(resp)
	}
}

func normalizeGitHubDelivery(deliveryID, eventName string, payload map[string]any) VerifiedDelivery {
	d := VerifiedDelivery{
		Kind:       "github",
		DeliveryID: deliveryID,
		Event:      eventName,
		Payload:    payload,
		ReceivedAt: time.Now(),
		ThreadID:   fmt.Sprintf("github:%s:%s", eventName, deliveryID),
	}
	if sender, ok := payload["sender"].(map[string]any); ok {
		d.Actor, _ = sender["login"].(string)
	}
	if repo, ok := payload["repository"].(map[string]any); ok {
		fullName, _ := repo["full_name"].(string)
		if issue, ok := payload["issue"].(map[string]any); ok {
			if num, ok := issue["number"].(float64); ok && fullName != "" {
				d.ThreadID = fmt.Sprintf("github:%s#%d", fullName, int(num))
			}
			d.BodyText, _ = issue["title"].(string)
		} else if pr, ok := payload["pull_request"].(map[string]any); ok {
			if num, ok := pr["number"].(float64); ok && fullName != "" {
				d.ThreadID = fmt.Sprintf("github:%s#%d", fullName, int(num))
			}
			d.BodyText, _ = pr["title"].(string)
		}
	}
	if comment, ok := payload["comment"].(map[string]any); ok {
		if body, ok := comment["body"].(string); ok && strings.TrimSpace(body) != "" {
			d.BodyText = body
		}
	}
	return d
}
