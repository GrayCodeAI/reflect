package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quotaHistoryLine(bucketStart int64, scope, key string, tokens int, cost float64, requests int, alerts string) string {
	return fmt.Sprintf(`{"scope":%q,"key":%q,"bucket_start":%d,"tokens":%d,"cost_usd":%v,"requests":%d,"alerts_fired":%s}`,
		scope, key, bucketStart, tokens, cost, requests, alerts)
}

func TestReadQuotaHistoryValidAndMalformed(t *testing.T) {
	bucket1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC).UnixNano()
	bucket2 := time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC).UnixNano()
	lines := []string{
		quotaHistoryLine(bucket1, "project", "/repo/a", 900, 0.75, 2, `["tokens_80"]`),
		``,                    // blank: skipped
		`not json at all`,     // malformed JSON: skipped
		`{"scope":"project"}`, // missing fields: skipped
		quotaHistoryLine(bucket1, "bogus", "/repo/a", 1, 0, 1, `[]`),       // bad scope: skipped
		quotaHistoryLine(bucket1, "project", "", 1, 0, 1, `[]`),            // empty key: skipped
		quotaHistoryLine(0, "project", "/repo/a", 1, 0, 1, `[]`),           // cumulative bucket: skipped
		quotaHistoryLine(bucket1, "project", "/repo/a", -5, 0, 1, `[]`),    // negative tokens: skipped
		strings.Repeat("x", maxQuotaHistoryLineBytes+1),                    // oversize line: drained/skipped
		quotaHistoryLine(bucket2, "agent", "explore", 42, 1.25, 3, `null`), // null alerts
	}
	// Final line intentionally unterminated (no trailing newline).
	path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	records, err := ReadQuotaHistory(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %+v, want the 2 valid lines only", records)
	}
	first := records[0]
	if first.Scope != "project" || first.Key != "/repo/a" || first.BucketStart != bucket1 ||
		first.Tokens != 900 || first.CostUSD != 0.75 || first.Requests != 2 ||
		len(first.AlertsFired) != 1 || first.AlertsFired[0] != "tokens_80" {
		t.Fatalf("first record = %+v, want project bucket %d 900/0.75/2 [tokens_80]", first, bucket1)
	}
	if got := first.BucketStartTime(); !got.Equal(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)) || got.Location() != time.UTC {
		t.Fatalf("BucketStartTime = %v, want 2026-01-01T10:00:00Z in UTC", got)
	}
	second := records[1]
	if second.Scope != "agent" || second.Key != "explore" || second.BucketStart != bucket2 ||
		second.Tokens != 42 || second.CostUSD != 1.25 || second.Requests != 3 {
		t.Fatalf("second record = %+v, want agent bucket %d 42/1.25/3", second, bucket2)
	}
	if second.AlertsFired == nil || len(second.AlertsFired) != 0 {
		t.Fatalf("null alerts_fired = %v, want normalized empty non-nil slice", second.AlertsFired)
	}
}

func TestReadQuotaHistoryMissingAndEmpty(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent-history.jsonl")
	records, err := ReadQuotaHistory(missing, 10)
	if err != nil {
		t.Fatalf("missing file err = %v, want nil (empty history)", err)
	}
	if len(records) != 0 {
		t.Fatalf("missing file records = %+v, want empty", records)
	}

	emptyPath := filepath.Join(t.TempDir(), "empty-history.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	records, err = ReadQuotaHistory(emptyPath, 10)
	if err != nil || len(records) != 0 {
		t.Fatalf("empty file = %+v, %v, want empty + nil err", records, err)
	}

	records, err = ReadQuotaHistory("", 10)
	if err != nil || len(records) != 0 {
		t.Fatalf("empty path = %+v, %v, want empty + nil err (in-memory store)", records, err)
	}
}

func TestReadQuotaHistoryBounded(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	var lines []string
	for i := 0; i < 600; i++ {
		lines = append(lines, quotaHistoryLine(base+int64(i), "project", "/repo/a", i, 0, 1, `[]`))
	}
	path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Explicit limit keeps the most recent records, file order kept.
	records, err := ReadQuotaHistory(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Tokens != 598 || records[1].Tokens != 599 {
		t.Fatalf("limit=2 records = %+v, want tokens 598,599", records)
	}

	// Non-positive limit means the default (50).
	records, err = ReadQuotaHistory(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != DefaultQuotaHistoryLimit || records[0].Tokens != 550 || records[len(records)-1].Tokens != 599 {
		t.Fatalf("default-limit len/first/last = %d/%d/%d, want %d/550/599",
			len(records), records[0].Tokens, records[len(records)-1].Tokens, DefaultQuotaHistoryLimit)
	}

	// Oversized limit is capped at the max.
	records, err = ReadQuotaHistory(path, 99999)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != MaxQuotaHistoryLimit || records[0].Tokens != 100 || records[len(records)-1].Tokens != 599 {
		t.Fatalf("capped len/first/last = %d/%d/%d, want %d/100/599",
			len(records), records[0].Tokens, records[len(records)-1].Tokens, MaxQuotaHistoryLimit)
	}
}

// The reader must decode exactly what the writer archives on prune.
func TestReadQuotaHistoryReadsStoreArchive(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
	bucket1Start, _ := quotaBucketStart(now, time.Hour)
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000, ProjectCostUSD: 10, Window: time.Hour}, &now)
	if _, err := store.Record("/repo/a", "explore", 800, 0.5); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := store.Record("/repo/a", "explore", 10, 0); err != nil {
		t.Fatal(err)
	}

	records, err := ReadQuotaHistory(path+"-history.jsonl", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("archived records = %+v, want project + agent for bucket 1", records)
	}
	proj := records[0]
	if proj.Scope != "project" || proj.Key != "/repo/a" || proj.BucketStart != bucket1Start ||
		proj.Tokens != 800 || proj.CostUSD != 0.5 || proj.Requests != 1 ||
		len(proj.AlertsFired) != 1 || proj.AlertsFired[0] != "tokens_80" {
		t.Fatalf("project archive record = %+v, want bucket %d 800/0.5/1 [tokens_80]", proj, bucket1Start)
	}
	agent := records[1]
	if agent.Scope != "agent" || agent.Key != "explore" || agent.BucketStart != bucket1Start || agent.Tokens != 800 {
		t.Fatalf("agent archive record = %+v, want bucket %d 800 tokens", agent, bucket1Start)
	}
}
