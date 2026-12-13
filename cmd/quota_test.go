package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

// setupQuotaHistoryForTest points the quota history command at a
// seeded temp file and restores the package globals afterwards.
func setupQuotaHistoryForTest(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldPath, oldJSON, oldLimit := quotaHistoryPath, quotaHistoryJSON, quotaHistoryLimit
	quotaHistoryPath = path
	quotaHistoryJSON = false
	quotaHistoryLimit = engine.DefaultQuotaHistoryLimit
	t.Cleanup(func() {
		quotaHistoryPath, quotaHistoryJSON, quotaHistoryLimit = oldPath, oldJSON, oldLimit
	})
	return path
}

func seedQuotaHistoryLines(n int) string {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	var lines []string
	for i := 0; i < n; i++ {
		bucket := base.Add(time.Duration(i) * time.Hour).UnixNano()
		alerts := `[]`
		if i == 0 {
			alerts = `["tokens_80"]`
		}
		lines = append(lines, fmt.Sprintf(
			`{"scope":"project","key":"/repo/a","bucket_start":%d,"tokens":%d,"cost_usd":0.75,"requests":%d,"alerts_fired":%s}`,
			bucket, 100*(i+1), i+1, alerts,
		))
	}
	return strings.Join(lines, "\n") + "\n"
}

func runQuotaHistoryForTest(t *testing.T) string {
	t.Helper()
	var sb strings.Builder
	c := quotaHistoryCmd
	c.SetOut(&sb)
	c.SetErr(&sb)
	if err := runQuotaHistory(c, nil); err != nil {
		t.Fatalf("runQuotaHistory: %v", err)
	}
	return sb.String()
}

func TestQuotaHistoryHumanTable(t *testing.T) {
	setupQuotaHistoryForTest(t, seedQuotaHistoryLines(2))
	out := runQuotaHistoryForTest(t)
	for _, want := range []string{
		"bucket_start", "scope", "key", "tokens", "cost_usd", "requests", "alerts_fired",
		"2026-01-01T10:00:00Z", "project", "/repo/a", "100", "0.7500", "tokens_80",
		"2026-01-01T11:00:00Z", "200", "-", // second record: no alerts
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q:\n%s", want, out)
		}
	}
}

func TestQuotaHistoryJSON(t *testing.T) {
	setupQuotaHistoryForTest(t, seedQuotaHistoryLines(2))
	quotaHistoryJSON = true
	out := runQuotaHistoryForTest(t)

	var records []engine.QuotaHistoryRecord
	if err := json.Unmarshal([]byte(out), &records); err != nil {
		t.Fatalf("decode --json output %q: %v", out, err)
	}
	if len(records) != 2 {
		t.Fatalf("json records = %+v, want 2", records)
	}
	wantBucket := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC).UnixNano()
	if rec := records[0]; rec.Scope != "project" || rec.Key != "/repo/a" ||
		rec.BucketStart != wantBucket || rec.Tokens != 100 || rec.CostUSD != 0.75 ||
		rec.Requests != 1 || len(rec.AlertsFired) != 1 || rec.AlertsFired[0] != "tokens_80" {
		t.Fatalf("first json record = %+v, want bucket %d 100/0.75/1 [tokens_80]", rec, wantBucket)
	}
	if records[1].Tokens != 200 || records[1].Requests != 2 {
		t.Fatalf("second json record = %+v, want 200 tokens/2 requests", records[1])
	}
}

func TestQuotaHistoryLimit(t *testing.T) {
	setupQuotaHistoryForTest(t, seedQuotaHistoryLines(3))
	quotaHistoryLimit = 2
	quotaHistoryJSON = true
	out := runQuotaHistoryForTest(t)

	var records []engine.QuotaHistoryRecord
	if err := json.Unmarshal([]byte(out), &records); err != nil {
		t.Fatalf("decode --json output %q: %v", out, err)
	}
	if len(records) != 2 || records[0].Tokens != 200 || records[1].Tokens != 300 {
		t.Fatalf("limited records = %+v, want the most recent 2 (tokens 200, 300)", records)
	}
}

func TestQuotaHistoryEmptyAndMissing(t *testing.T) {
	// Missing file: clear message, exit 0 (no error returned).
	path := setupQuotaHistoryForTest(t, "")
	out := runQuotaHistoryForTest(t)
	if !strings.Contains(out, "No quota history recorded yet.") {
		t.Errorf("missing-file output = %q, want clear no-history message", out)
	}
	if !strings.Contains(out, path) {
		t.Errorf("missing-file output = %q, want the history path %q named", out, path)
	}

	// Empty file with --json: an empty array, not null.
	setupQuotaHistoryForTest(t, "")
	quotaHistoryJSON = true
	out = runQuotaHistoryForTest(t)
	if strings.TrimSpace(out) != "[]" {
		t.Errorf("empty --json output = %q, want []", out)
	}
}
