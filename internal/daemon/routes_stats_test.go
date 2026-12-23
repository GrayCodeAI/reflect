package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

func TestDaemon_StatsReadSessionsAndLedger(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())
	get := func(query string) (stats StatsResponse) {
		t.Helper()
		resp, err := http.Get("http://" + addr + "/v1/stats" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
			t.Fatal(err)
		}
		return stats
	}
	if got := get(""); got.TotalSessions != 0 || got.Models == nil {
		t.Errorf("without data: %+v", got)
	}

	if err := session.Save(&session.Session{ID: "one", Model: "opus", Messages: []session.Message{
		{Role: "user", Content: "hi"}, {Role: "assistant", ToolUse: []session.ToolCall{{ID: "1", Name: "Read"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, r := range []usage.Record{
		{Model: "sonnet", TotalCost: 0.10, CreatedAtMS: now.AddDate(0, 0, -10).UnixMilli()},
		{Model: "opus", TotalCost: 0.50, CreatedAtMS: now.UnixMilli()},
		{Model: "opus", TotalCost: 0.25, CreatedAtMS: now.UnixMilli()},
		{Model: "opus", TotalCost: 9.99, CreatedAtMS: now.AddDate(0, 0, -40).UnixMilli()},
	} {
		if err := usage.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	got := get("")
	if got.TotalSessions != 1 || got.TotalMessages != 2 || got.TotalToolCalls != 1 || got.ActiveDays != 2 {
		t.Errorf("sessions of the default 30 days: %+v", got)
	}
	if diff := got.TotalCostUSD - 0.85; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("cost of the default 30 days: %v", got.TotalCostUSD)
	}
	if len(got.Models) != 2 || got.Models[0] != (ModelStatResp{Model: "opus", Requests: 2, CostUSD: 0.75}) || got.Models[1].Model != "sonnet" {
		t.Errorf("models: %+v", got.Models)
	}
	if got := get("?days=5"); len(got.Models) != 1 || got.ActiveDays != 1 {
		t.Errorf("last 5 days: %+v", got)
	}
}
