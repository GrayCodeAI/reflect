package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// quotaWindowStore builds a windowed store whose clock is driven by the
// mutable *now, so tests advance time deterministically across buckets.
func quotaWindowStore(path string, limits QuotaLimits, now *time.Time) *QuotaStore {
	return NewQuotaStoreWithClock(path, limits, func() time.Time { return *now })
}

func bucketKeyFor(t time.Time, window time.Duration) string {
	start, _ := quotaBucketStart(t, window)
	return strconv.FormatInt(start, 10)
}

func TestQuotaWindowRotationWithInjectedClock(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
	window := time.Hour
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000, Window: window}, &now)

	// 800/1000 in the 10:00 bucket fires the 80% warning once.
	alerts, err := store.Record("/repo/a", "", 800, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Level != "warning" || alerts[0].Window != window ||
		!alerts[0].WindowStart.Equal(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("window-1 alerts = %+v, want one 80%% warning stamped with the 10:00 bucket", alerts)
	}
	// Same bucket: 900/1000, no duplicate warning, counter accumulates.
	alerts, err = store.Record("/repo/a", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("same-window alerts = %+v, want none (80%% already fired)", alerts)
	}
	c, ok := store.Counter("project", "/repo/a")
	wantStart, _ := quotaBucketStart(now, window)
	if !ok || c.Tokens != 900 || c.Requests != 2 || c.WindowStart != wantStart {
		t.Fatalf("counter = %+v ok=%v, want 900 tokens/2 requests in bucket %d", c, ok, wantStart)
	}

	// Cross into the 11:00 bucket: reading rotates — the current bucket
	// is empty, so Counter reports no counter for this window.
	now = time.Date(2026, 1, 1, 11, 5, 0, 0, time.UTC)
	if c, ok := store.Counter("project", "/repo/a"); ok {
		t.Fatalf("counter after rotation = %+v, want not-ok (new bucket empty)", c)
	}
	// Writing in the new bucket starts from zero, not from 900.
	alerts, err = store.Record("/repo/a", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("new-window alerts = %+v, want none at 100/1000", alerts)
	}
	c, ok = store.Counter("project", "/repo/a")
	if !ok || c.Tokens != 100 || c.Requests != 1 {
		t.Fatalf("rotated counter = %+v ok=%v, want 100 tokens/1 request", c, ok)
	}

	// Persisted file: version 2, only the current bucket survives, and
	// the flat v1 fields mirror it for older builds.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f quotaFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 2 {
		t.Fatalf("persisted version = %d, want 2 (file: %s)", f.Version, raw)
	}
	entry := f.Projects["/repo/a"]
	if entry == nil || entry.Tokens != 100 {
		t.Fatalf("flat mirror = %+v, want current-bucket 100 tokens", entry)
	}
	if len(entry.Windows) != 1 {
		t.Fatalf("persisted buckets = %d (%v), want only the current bucket", len(entry.Windows), entry.Windows)
	}
	if b := entry.Windows[bucketKeyFor(now, window)]; b == nil || b.Tokens != 100 {
		t.Fatalf("current bucket = %+v, want 100 tokens under key %s", b, bucketKeyFor(now, window))
	}
}

func TestQuotaAlertRefiresInNewWindow(t *testing.T) {
	now := time.Date(2026, 3, 2, 0, 30, 0, 0, time.UTC)
	window := time.Hour
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	limits := QuotaLimits{ProjectTokens: 1000, Window: window}
	store := quotaWindowStore(path, limits, &now)

	alerts, err := store.Record("/repo/a", "", 800, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Level != "warning" {
		t.Fatalf("window-1 alerts = %+v, want one warning", alerts)
	}

	// Next window: the identical crossing fires again (once per window),
	// and the 100% crossing is armed again too.
	now = now.Add(window)
	alerts, err = store.Record("/repo/a", "", 800, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Level != "warning" || alerts[0].Axis != "tokens" ||
		!alerts[0].WindowStart.Equal(now.Truncate(window)) {
		t.Fatalf("window-2 alerts = %+v, want the 80%% warning re-fired in the new bucket", alerts)
	}
	if !strings.Contains(alerts[0].Detail, "window starting") {
		t.Fatalf("windowed alert detail = %q, want the window start named", alerts[0].Detail)
	}
	alerts, err = store.Record("/repo/a", "", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Level != "limit_reached" {
		t.Fatalf("window-2 crossing alerts = %+v, want one limit_reached", alerts)
	}
	// Still in window 2: no further alerts past 100%.
	alerts, err = store.Record("/repo/a", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("window-2 over-limit alerts = %+v, want dedupe within the window", alerts)
	}
}

func TestQuotaStoreLoadsLegacyV1File(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
	window := time.Hour
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	// Exactly the pre-window v1 shape a cumulative build would have left.
	legacy := `{"version":1,"projects":{"/repo/a":{"tokens":800,"cost_usd":1.5,"requests":3,"alerted":{"tokens_80":true}}},"agents":{"explore":{"tokens":50,"cost_usd":0.5,"requests":1}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	// Windowed open: v1 counters (and their alert state) migrate into
	// the current window — counted, not forgiven, not re-alerted.
	store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000, ProjectCostUSD: 10, Window: window}, &now)
	c, ok := store.Counter("project", "/repo/a")
	wantStart, _ := quotaBucketStart(now, window)
	if !ok || c.Tokens != 800 || c.CostUSD != 1.5 || c.Requests != 3 || c.WindowStart != wantStart {
		t.Fatalf("migrated counter = %+v ok=%v, want legacy values in the current bucket", c, ok)
	}
	if !c.Alerted["tokens_80"] {
		t.Fatalf("migrated alerted state = %v, want tokens_80 preserved", c.Alerted)
	}
	// 900/1000: the migrated 80% state suppresses a re-fire.
	alerts, err := store.Record("/repo/a", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("post-migration alerts = %+v, want none (80%% already alerted)", alerts)
	}
	// 1100/1000: the 100% alert is still armed and fires.
	alerts, err = store.Record("/repo/a", "", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Level != "limit_reached" {
		t.Fatalf("post-migration crossing alerts = %+v, want one limit_reached", alerts)
	}
	// Agent counters migrate too.
	ac, ok := store.Counter("agent", "explore")
	if !ok || ac.Tokens != 50 || ac.Requests != 1 {
		t.Fatalf("migrated agent counter = %+v ok=%v, want 50/1", ac, ok)
	}
	// The save after migration rewrites the file as version 2.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f quotaFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 2 || f.Projects["/repo/a"] == nil || f.Projects["/repo/a"].Tokens != 1100 {
		t.Fatalf("rewritten file = %s, want version 2 with 1100 flat tokens", raw)
	}

	// Cumulative open of a fresh copy of the same v1 file behaves
	// exactly as before windows existed.
	path2 := filepath.Join(t.TempDir(), "usage_quotas.json")
	if err := os.WriteFile(path2, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	cum := quotaWindowStore(path2, QuotaLimits{ProjectTokens: 1000}, &now)
	c, ok = cum.Counter("project", "/repo/a")
	if !ok || c.Tokens != 800 || c.WindowStart != 0 {
		t.Fatalf("cumulative legacy counter = %+v ok=%v, want 800 with no window", c, ok)
	}
	if _, ok := c.Windows["0"]; !ok || len(c.Windows) != 1 {
		t.Fatalf("cumulative buckets = %v, want only the \"0\" bucket", c.Windows)
	}
}

func TestQuotaWindowZeroConfigCumulativeRegression(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	// No Window: advancing the clock days must never rotate counters.
	store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000}, &now)
	if _, err := store.Record("/repo/a", "", 800, 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(72 * time.Hour)
	alerts, err := store.Record("/repo/a", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("cumulative alerts after clock advance = %+v, want dedupe as before", alerts)
	}
	c, ok := store.Counter("project", "/repo/a")
	if !ok || c.Tokens != 900 || c.WindowStart != 0 {
		t.Fatalf("cumulative counter = %+v ok=%v, want 900 accumulated, no window", c, ok)
	}
	// Zero-config surface: a window alone enables nothing, IsZero holds,
	// and a negative window is rejected by Validate.
	if limits := (UsageLimits{QuotaWindow: time.Hour}); !limits.IsZero() || limits.QuotaEnabled() {
		t.Fatalf("window-only limits = %+v, want still zero/disabled", limits)
	}
	if err := (UsageLimits{QuotaWindow: -time.Second}).Validate(); err == nil {
		t.Fatal("negative quota window must fail validation")
	}
	if err := (UsageLimits{QuotaWindow: time.Hour}).Validate(); err != nil {
		t.Fatalf("positive quota window must validate: %v", err)
	}
	// Session wiring: quota + window installs a windowed store.
	s := NewSessionWithClient(&conversationalStreamClient{}, "test", "test-model", "", nil, false)
	if err := s.SetUsageLimits(UsageLimits{ProjectTokenQuota: 1000, QuotaWindow: time.Hour, QuotaPath: path}); err != nil {
		t.Fatal(err)
	}
	if store := s.quotaStoreIfSet(); store == nil || store.Limits().Window != time.Hour {
		t.Fatalf("session quota store = %v, want installed with a 1h window", store)
	}
}

func TestQuotaWindowRotationOnReadFreshStore(t *testing.T) {
	now := time.Date(2026, 5, 1, 8, 10, 0, 0, time.UTC)
	window := 30 * time.Minute
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	limits := QuotaLimits{ProjectTokens: 100, Window: window}

	store := quotaWindowStore(path, limits, &now)
	if _, err := store.Record("/repo/a", "", 90, 0); err != nil {
		t.Fatal(err)
	}

	// A fresh process/store in the next bucket sees no current-window
	// counter on read alone (rotation without any write), and a record
	// there starts from zero — the stale bucket in the file is pruned
	// by that write.
	now = now.Add(window)
	fresh := quotaWindowStore(path, limits, &now)
	if c, ok := fresh.Counter("project", "/repo/a"); ok {
		t.Fatalf("fresh-store counter in new bucket = %+v, want not-ok", c)
	}
	if _, err := fresh.Record("/repo/a", "", 10, 0); err != nil {
		t.Fatal(err)
	}
	c, ok := fresh.Counter("project", "/repo/a")
	if !ok || c.Tokens != 10 || c.Requests != 1 {
		t.Fatalf("counter after fresh rotation = %+v ok=%v, want 10/1", c, ok)
	}
}
