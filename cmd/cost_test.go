package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	analytics "github.com/GrayCodeAI/reflect/internal/observability"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

// withCostStateDir points REFLECT_STATE_DIR at a fresh temp dir so cost
// command tests never read (or write) the developer's real ledger.
func withCostStateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", dir)
	return dir
}

// withCostFlags snapshots and restores the cost command flag variables.
func withCostFlags(t *testing.T) {
	t.Helper()
	session, since := costSession, costSince
	analyzeJSON, summaryJSON := costAnalyzeJSON, costSummaryJSON
	t.Cleanup(func() {
		costSession, costSince = session, since
		costAnalyzeJSON, costSummaryJSON = analyzeJSON, summaryJSON
	})
}

// costFixture is one usage-ledger generation seeded through the real
// writer (usage.Append), the same append recordStreamUsage performs.
type costFixture struct {
	SessionID string
	Model     string
	TaskType  string
	CostUSD   float64
	Age       time.Duration
}

func writeCostFixture(t *testing.T, entries []costFixture) {
	t.Helper()
	for _, e := range entries {
		err := usage.Append(usage.Record{
			CreatedAtMS:  time.Now().Add(-e.Age).UnixMilli(),
			SessionID:    e.SessionID,
			Model:        e.Model,
			TaskType:     e.TaskType,
			InputTokens:  100,
			OutputTokens: 10,
			TotalCost:    e.CostUSD,
		})
		if err != nil {
			t.Fatalf("append cost fixture: %v", err)
		}
	}
}

func TestCostAnalyze_JSON_Empty(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costAnalyzeJSON = true

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)

	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE returned error: %v", err)
	}

	var report analytics.OptimizationReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("decoding JSON output %q: %v", buf.String(), err)
	}
	if report.TotalSpend != 0 {
		t.Errorf("expected zero total_spend, got %f", report.TotalSpend)
	}
	if report.ByModel == nil || len(report.ByModel) != 0 {
		t.Errorf("expected empty by_model map, got %v", report.ByModel)
	}
}

func TestCostSummary_JSON_Empty(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSummaryJSON = true

	var buf bytes.Buffer
	costSummaryCmd.SetOut(&buf)
	costSummaryCmd.SetErr(&buf)

	if err := costSummaryCmd.RunE(costSummaryCmd, nil); err != nil {
		t.Fatalf("RunE returned error: %v", err)
	}

	var report analytics.OptimizationReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("decoding JSON output %q: %v", buf.String(), err)
	}
	if report.YieldRate != 0 {
		t.Errorf("expected zero yield_rate, got %f", report.YieldRate)
	}
}

func TestCostAnalyze_Text_Empty(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costAnalyzeJSON = false

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)

	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE returned error: %v", err)
	}

	out := buf.String()
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Error("text mode should not start with '{'")
	}
	if !strings.Contains(out, "No cost data recorded yet") {
		t.Errorf("expected empty-state notice, got: %q", out)
	}
	if !strings.Contains(out, "usage.jsonl") {
		t.Errorf("empty state should point at the usage ledger, got: %q", out)
	}
	if strings.Contains(out, "cost.jsonl") {
		t.Errorf("empty state still points at the dead cost.jsonl ledger: %q", out)
	}
}

func TestCostAnalyze_ReportsLedgerTotals(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costAnalyzeJSON = false
	writeCostFixture(t, []costFixture{
		{SessionID: "ses-1", Model: "gpt-4o", TaskType: "code", CostUSD: 0.01, Age: 2 * time.Hour},
		{SessionID: "ses-2", Model: "claude-3-5", TaskType: "chat", CostUSD: 0.02, Age: 2 * time.Hour},
		{SessionID: "ses-1", Model: "old-model", TaskType: "code", CostUSD: 9.0, Age: 72 * time.Hour},
	})

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)
	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Cost analysis (all)",
		"Total spend:      $9.0300",
		"gpt-4o",
		"claude-3-5",
		"old-model",
		"Spend by Model",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("analyze output missing %q:\n%s", want, out)
		}
	}
}

func TestCostAnalyze_SessionFilter(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSession = "ses-2"
	writeCostFixture(t, []costFixture{
		{SessionID: "ses-1", Model: "gpt-4o", TaskType: "code", CostUSD: 0.01, Age: time.Hour},
		{SessionID: "ses-2", Model: "claude-3-5", TaskType: "chat", CostUSD: 0.02, Age: time.Hour},
	})

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)
	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "session ses-2, all") {
		t.Errorf("scope label missing session filter:\n%s", out)
	}
	if !strings.Contains(out, "Total spend:      $0.0200") {
		t.Errorf("session-filtered total wrong:\n%s", out)
	}
	if strings.Contains(out, "gpt-4o") {
		t.Errorf("session filter leaked ses-1 entries:\n%s", out)
	}
}

func TestCostAnalyze_SinceFilter(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSince = "24h"
	writeCostFixture(t, []costFixture{
		{SessionID: "ses-1", Model: "fresh-model", TaskType: "code", CostUSD: 0.01, Age: 2 * time.Hour},
		{SessionID: "ses-1", Model: "old-model", TaskType: "code", CostUSD: 9.0, Age: 72 * time.Hour},
	})

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)
	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Cost analysis (24h)") {
		t.Errorf("window label missing:\n%s", out)
	}
	if !strings.Contains(out, "Total spend:      $0.0100") {
		t.Errorf("window-filtered total wrong:\n%s", out)
	}
	if strings.Contains(out, "old-model") {
		t.Errorf("24h window included 3-day-old entry:\n%s", out)
	}
}

func TestCostAnalyze_RejectsInvalidSince(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSince = "1y"

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)
	err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil)
	if err == nil {
		t.Fatal("RunE succeeded with --since 1y, want error")
	}
	if !strings.Contains(err.Error(), "invalid --since") {
		t.Errorf("error = %v, want invalid --since", err)
	}
}

func TestCostSummary_ReportsLedgerTotals(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSummaryJSON = false
	writeCostFixture(t, []costFixture{
		{SessionID: "ses-1", Model: "gpt-4o", TaskType: "code", CostUSD: 0.0123, Age: 2 * time.Hour},
		{SessionID: "ses-1", Model: "claude-3-5", TaskType: "chat", CostUSD: 0.0456, Age: 2 * time.Hour},
	})

	var buf bytes.Buffer
	costSummaryCmd.SetOut(&buf)
	costSummaryCmd.SetErr(&buf)
	if err := costSummaryCmd.RunE(costSummaryCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Cost summary (all)",
		"Total spend:      $0.0579",
		"Yield rate:       100.0%",
		"Spend by model:",
		// Most expensive first; the model column is 28 chars wide.
		"claude-3-5",
		"1 calls  $0.0456",
		"gpt-4o",
		"1 calls  $0.0123",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary output missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "claude-3-5") > strings.Index(out, "gpt-4o") {
		t.Errorf("models not ordered by cost descending:\n%s", out)
	}
}

// TestCostSummary_ReadsLedgerWrittenGeneration is the end-to-end proof the
// old hand-seeded cost.jsonl fixture masked: a generation written through
// the live ledger writer (usage.Append, as recordStreamUsage does) shows
// up as non-empty spend in `reflect cost summary`.
func TestCostSummary_ReadsLedgerWrittenGeneration(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costSummaryJSON = false

	if err := usage.Append(usage.Record{
		CreatedAtMS:      time.Now().UnixMilli(),
		SessionID:        "ses-live",
		Model:            "live/model",
		Provider:         "live",
		InputTokens:      1000,
		OutputTokens:     60,
		CacheReadTokens:  800,
		CacheWriteTokens: 100,
		ReasoningTokens:  50,
		TotalCost:        0.0025,
		TaskType:         "code",
	}); err != nil {
		t.Fatalf("usage.Append: %v", err)
	}

	var buf bytes.Buffer
	costSummaryCmd.SetOut(&buf)
	costSummaryCmd.SetErr(&buf)
	if err := costSummaryCmd.RunE(costSummaryCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "No cost data recorded yet") {
		t.Fatalf("cost summary ignored ledger-written generation:\n%s", out)
	}
	for _, want := range []string{"Total spend:      $0.0025", "live/model"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary output missing %q:\n%s", want, out)
		}
	}
}

func TestCostAnalyze_JSON_Fixture(t *testing.T) {
	withCostStateDir(t)
	withCostFlags(t)
	costAnalyzeJSON = true
	writeCostFixture(t, []costFixture{
		{SessionID: "ses-1", Model: "gpt-4o", TaskType: "code", CostUSD: 0.01, Age: time.Hour},
		{SessionID: "ses-2", Model: "claude-3-5", TaskType: "chat", CostUSD: 0.02, Age: time.Hour},
	})

	var buf bytes.Buffer
	costAnalyzeCmd.SetOut(&buf)
	costAnalyzeCmd.SetErr(&buf)
	if err := costAnalyzeCmd.RunE(costAnalyzeCmd, nil); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	var report analytics.OptimizationReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("decoding JSON output %q: %v", buf.String(), err)
	}
	if report.TotalSpend != 0.03 {
		t.Errorf("TotalSpend = %v, want 0.03", report.TotalSpend)
	}
	if report.ByModel["gpt-4o"] == nil || report.ByModel["claude-3-5"] == nil {
		t.Errorf("ByModel missing fixture models: %v", report.ByModel)
	}
}
