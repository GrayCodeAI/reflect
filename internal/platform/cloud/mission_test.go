package cloud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCloudMissionControlAndMockupSnapshotClient(t *testing.T) {
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer hwc_test_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/heartbeat"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"accepted":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/attention":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":true}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/attention"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []CloudAttentionItem{
					{
						ID:               "attn_0000000000000001",
						SessionID:        "sess_0000000000000001",
						Status:           "resolved",
						ResolutionAction: "approve",
						ResolutionNote:   "Ship it",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/mockup-snapshots":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"snapshot": PublishedMockupSnapshot{
					ID:         "snap_0000000000000001",
					ProjectID:  "proj_0000000000000001",
					SpecSlug:   "checkout",
					Name:       "index.html",
					HTMLSHA256: strings.Repeat("a", 64),
					Status:     "pending",
					ReviewPath: "/dashboard/reviews?projectId=proj_0000000000000001&snapshotId=snap_0000000000000001",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := New(Config{
		Endpoint:    srv.URL,
		DeviceToken: "hwc_test_token",
	})
	pct := 75
	waiting := true
	if err := client.SendMissionHeartbeat(context.Background(), MissionHeartbeat{
		SessionID:           "sess_0000000000000001",
		ProjectID:           "proj_0000000000000001",
		MissionTitle:        "Checkout flow",
		CurrentPhase:        "mockup-review",
		ProgressPercent:     &pct,
		WaitingForAttention: &waiting,
	}); err != nil {
		t.Fatalf("SendMissionHeartbeat: %v", err)
	}

	if err := client.UpsertAttentionItem(context.Background(), AttentionUpsert{
		ItemID:    "attn_0000000000000001",
		ProjectID: "proj_0000000000000001",
		SessionID: "sess_0000000000000001",
		Kind:      "approval",
		Title:     "Approve mockup",
		Summary:   "Diff passed",
	}); err != nil {
		t.Fatalf("UpsertAttentionItem: %v", err)
	}

	items, err := client.PollSessionAttention(context.Background(), "sess_0000000000000001")
	if err != nil || len(items) != 1 || items[0].ResolutionAction != "approve" {
		t.Fatalf("PollSessionAttention: items=%+v err=%v", items, err)
	}

	pub, err := client.PublishMockupSnapshot(context.Background(), MockupSnapshotUpload{
		SnapshotID:  "snap_0000000000000001",
		ProjectID:   "proj_0000000000000001",
		SpecSlug:    "checkout",
		Name:        "index.html",
		HTMLContent: "<html><body><h1>Hi</h1></body></html>",
	})
	if err != nil || !strings.Contains(pub.ReviewPath, "/dashboard/reviews?") {
		t.Fatalf("PublishMockupSnapshot: pub=%+v err=%v", pub, err)
	}
	if len(seenPaths) != 4 {
		t.Fatalf("expected 4 requests, got %v", seenPaths)
	}
}
