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

// Tail-compaction keeps exactly the last N valid records in file
// order and drops corrupt lines on rewrite.
func TestQuotaHistoryCompactionKeepsLastNValidAndDropsCorrupt(t *testing.T) {
	if QuotaHistoryRetainedRecords != 10_000 || QuotaHistoryRetainedRecords <= MaxQuotaHistoryLimit {
		t.Fatalf("retained cap = %d, want 10000 with headroom over reader max %d",
			QuotaHistoryRetainedRecords, MaxQuotaHistoryLimit)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	valid := func(tokens int) string {
		return quotaHistoryLine(base+int64(tokens), "project", "/repo/a", tokens, 0, 1, `[]`)
	}
	lines := []string{
		valid(0),
		`not json at all`, // corrupt: dropped on rewrite
		valid(1),
		``, // blank: dropped
		valid(2),
		quotaHistoryLine(base, "bogus", "/repo/a", 99, 0, 1, `[]`), // invalid record: dropped
		strings.Repeat("x", maxQuotaHistoryLineBytes+1),            // oversize: dropped
		valid(3),
		valid(4),
		valid(5),
	}
	path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	compacted, err := compactQuotaHistoryFile(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !compacted {
		t.Fatalf("compacted = false, want rewrite keeping last 3 valid")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gotLines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	wantLines := []string{valid(3), valid(4), valid(5)}
	if len(gotLines) != len(wantLines) {
		t.Fatalf("compacted lines = %d (%q), want %d", len(gotLines), gotLines, len(wantLines))
	}
	for i := range wantLines {
		if gotLines[i] != wantLines[i] {
			t.Fatalf("line %d = %q, want %q (last valid records, corrupt dropped)", i, gotLines[i], wantLines[i])
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("compacted file perm = %v, %v, want 0600", info.Mode().Perm(), err)
	}
}

// At or under the cap, compaction is a no-op: the file (corrupt lines
// included) is left byte-identical. A missing file is a no-op too.
func TestQuotaHistoryCompactionNoRewriteAtOrUnderCap(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	content := quotaHistoryLine(base, "project", "/repo/a", 1, 0, 1, `[]`) + "\n" +
		"garbage line\n" +
		quotaHistoryLine(base+1, "project", "/repo/a", 2, 0, 1, `[]`) + "\n"
	path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	compacted, err := compactQuotaHistoryFile(path, 5)
	if err != nil {
		t.Fatal(err)
	}
	if compacted {
		t.Fatalf("compacted = true at/under cap, want no rewrite")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != content {
		t.Fatalf("file changed under cap:\n got %q\nwant %q", raw, content)
	}

	missing := filepath.Join(t.TempDir(), "absent-history.jsonl")
	compacted, err = compactQuotaHistoryFile(missing, 3)
	if err != nil || compacted {
		t.Fatalf("missing file compaction = %v, %v, want false, nil", compacted, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing file must stay missing, stat err = %v", err)
	}
}

// A compaction failure (temp file cannot be created in a read-only
// directory) is reported by the helper and leaves the original intact.
func TestQuotaHistoryCompactionFailureLeavesFileIntact(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory does not block root")
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	var lines []string
	for i := 0; i < 5; i++ {
		lines = append(lines, quotaHistoryLine(base+int64(i), "project", "/repo/a", i, 0, 1, `[]`))
	}
	content := strings.Join(lines, "\n") + "\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "usage_quotas.json-history.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	compacted, err := compactQuotaHistoryFile(path, 2)
	if err == nil {
		t.Fatalf("compacted = %v, want error creating temp in read-only dir", compacted)
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(raw) != content {
		t.Fatalf("original file changed after failed compaction:\n got %q\nwant %q", raw, content)
	}
	entries, rerr := os.ReadDir(dir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(entries) != 1 {
		t.Fatalf("dir entries after failed compaction = %d, want only the history file", len(entries))
	}
}

// Through the store append path, a compaction failure is non-fatal:
// the append succeeds (records stay in place) and the warning is
// latched once per store.
func TestQuotaHistoryAppendToleratesCompactionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory does not block root")
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	dir := t.TempDir()
	quotaPath := filepath.Join(dir, "usage_quotas.json")
	historyPath := quotaPath + "-history.jsonl"
	var sb strings.Builder
	for i := 0; i < QuotaHistoryRetainedRecords+1; i++ {
		sb.WriteString(quotaHistoryLine(base+int64(i), "project", "/repo/a", i, 0, 1, `[]`))
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(historyPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	store := NewQuotaStore(quotaPath, QuotaLimits{ProjectTokens: 1000})
	rec := quotaHistoryRecord{Scope: "project", Key: "/repo/a", BucketStart: base + 99_999, Tokens: 424242, Requests: 1, AlertsFired: []string{}}
	if err := store.appendQuotaHistoryLocked([]quotaHistoryRecord{rec}); err != nil {
		t.Fatalf("compaction failure must not fail the append: %v", err)
	}
	if !store.historyCompactWarned {
		t.Fatalf("compaction failure must latch the once-per-store warning")
	}
	// Second append: still tolerated, warning stays latched (once).
	rec.Tokens = 424243
	if err := store.appendQuotaHistoryLocked([]quotaHistoryRecord{rec}); err != nil {
		t.Fatalf("second append after compaction failure: %v", err)
	}
	if !store.historyCompactWarned {
		t.Fatalf("warning latch lost")
	}
	raw, err := os.ReadFile(historyPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n"); n != QuotaHistoryRetainedRecords+3 {
		t.Fatalf("history lines = %d, want uncompacted %d (seed %d + 2 appends)",
			n, QuotaHistoryRetainedRecords+3, QuotaHistoryRetainedRecords+1)
	}
	if !strings.Contains(string(raw), `"tokens":424243`) {
		t.Fatalf("appended record missing after tolerated compaction failure")
	}
}

// Neither the history reader nor the store's read-rotation Counter
// path may compact: both leave an over-cap file byte-identical.
func TestQuotaHistoryReadPathNeverCompacts(t *testing.T) {
	seedOverCap := func(t *testing.T, historyPath string) string {
		t.Helper()
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
		var sb strings.Builder
		for i := 0; i < QuotaHistoryRetainedRecords+5; i++ {
			sb.WriteString(quotaHistoryLine(base+int64(i), "project", "/repo/a", i, 0, 1, `[]`))
			sb.WriteByte('\n')
		}
		sb.WriteString("corrupt tail line\n")
		if err := os.WriteFile(historyPath, []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return sb.String()
	}

	t.Run("ReadQuotaHistory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "usage_quotas.json-history.jsonl")
		before := seedOverCap(t, path)
		records, err := ReadQuotaHistory(path, MaxQuotaHistoryLimit)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != MaxQuotaHistoryLimit {
			t.Fatalf("records = %d, want reader cap %d", len(records), MaxQuotaHistoryLimit)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != before {
			t.Fatalf("ReadQuotaHistory compacted the file (len %d -> %d), reads must never write", len(before), len(raw))
		}
	})

	t.Run("Counter read rotation", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
		path := filepath.Join(t.TempDir(), "usage_quotas.json")
		store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000, Window: time.Hour}, &now)
		if _, err := store.Record("/repo/a", "", 800, 0); err != nil {
			t.Fatal(err)
		}
		before := seedOverCap(t, path+"-history.jsonl")
		now = now.Add(time.Hour) // next bucket: the read rotates in memory only
		if c, ok := store.Counter("project", "/repo/a"); ok {
			t.Fatalf("counter after rotation = %+v, want not-ok", c)
		}
		raw, err := os.ReadFile(path + "-history.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != before {
			t.Fatalf("Counter read path compacted/archived the history (len %d -> %d)", len(before), len(raw))
		}
	})
}

// End to end: a persisting-prune append past the retention cap bounds
// the file to the last QuotaHistoryRetainedRecords valid records,
// with the just-archived record last.
func TestQuotaHistoryCompactionBoundsStoreHistoryPastRetention(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	historyPath := path + "-history.jsonl"
	store := quotaWindowStore(path, QuotaLimits{ProjectTokens: 1000, Window: time.Hour}, &now)
	if _, err := store.Record("/repo/a", "", 800, 0); err != nil {
		t.Fatal(err)
	}
	// Seed an over-cap history (tokens 0..10004) between rotations.
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	var sb strings.Builder
	for i := 0; i < QuotaHistoryRetainedRecords+5; i++ {
		sb.WriteString(quotaHistoryLine(base+int64(i), "project", "/repo/seed", i, 0, 1, `[]`))
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(historyPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Hour)
	if _, err := store.Record("/repo/a", "", 10, 0); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(historyPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n"); n != QuotaHistoryRetainedRecords {
		t.Fatalf("history lines after compaction = %d, want retained cap %d", n, QuotaHistoryRetainedRecords)
	}
	firstLine := strings.SplitN(string(raw), "\n", 2)[0]
	// 10005 seeded + 1 appended = 10006 valid; dropping the oldest 6
	// leaves the seeded token-6 record first.
	if !strings.Contains(firstLine, `"tokens":6,`) {
		t.Fatalf("first retained line = %q, want seeded token 6", firstLine)
	}
	records, err := ReadQuotaHistory(historyPath, MaxQuotaHistoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	last := records[len(records)-1]
	if last.Key != "/repo/a" || last.Tokens != 800 || last.Requests != 1 {
		t.Fatalf("last retained record = %+v, want the just-archived expired bucket (800 tokens)", last)
	}
}
