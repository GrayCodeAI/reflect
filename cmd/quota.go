package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/spf13/cobra"
)

// `reflect quota history` surfaces the expired quota buckets the
// QuotaStore archives to <quota>-history.jsonl on window rotation.
// The history file is append-only from the writer's side; this
// command is strictly read-only — it never writes, rotates, or
// prunes the quota or history files. Distinct from `reflect usage`,
// which summarizes the per-generation usage ledger.

var (
	quotaHistoryJSON  bool
	quotaHistoryLimit int
	// quotaHistoryPath overrides the history file for tests; empty
	// uses engine.DefaultQuotaHistoryPath().
	quotaHistoryPath string
)

var quotaCmd = &cobra.Command{
	Use:   "quota",
	Short: "Inspect persisted per-project/agent usage quotas",
	Long: `Inspect the persisted per-project/agent usage-quota counters.

Expired-window archives are shown by "reflect quota history".
This command is read-only.`,
}

var quotaHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "Show archived expired quota-window buckets",
	Long: `Show archived expired quota-window buckets from the quota-history
file (<quota path>-history.jsonl by default), most recent last.

Each record is one expired bucket: its bucket start (UTC), scope and
key, tokens, cost, requests, and the alerts that fired in it.

Use --json to emit the parsed records as a JSON array, and --limit N
to bound the result to the most recent N records (default 50, max 500).
A missing or empty history file is reported as such, exit 0.`,
	Args: cobra.NoArgs,
	RunE: runQuotaHistory,
}

func init() {
	quotaHistoryCmd.Flags().BoolVar(&quotaHistoryJSON, "json", false, "output the records as JSON")
	quotaHistoryCmd.Flags().IntVar(&quotaHistoryLimit, "limit", engine.DefaultQuotaHistoryLimit, "max records to show (most recent; capped)")
	quotaCmd.AddCommand(quotaHistoryCmd)
	rootCmd.AddCommand(quotaCmd)
}

func runQuotaHistory(cmd *cobra.Command, _ []string) error {
	path := quotaHistoryPath
	if path == "" {
		path = engine.DefaultQuotaHistoryPath()
	}
	records, err := engine.ReadQuotaHistory(path, quotaHistoryLimit)
	if err != nil {
		return err
	}

	if quotaHistoryJSON {
		if records == nil {
			records = []engine.QuotaHistoryRecord{}
		}
		raw, err := json.MarshalIndent(records, "", "  ")
		if err != nil {
			return fmt.Errorf("quota history: marshal json: %w", err)
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
		return nil
	}

	if len(records) == 0 {
		cmd.Println(auditTint("No quota history recorded yet.", textMuted))
		cmd.Println(auditTint("History file: "+path, textMuted))
		return nil
	}
	_, _ = fmt.Fprint(cmd.OutOrStdout(), formatQuotaHistory(records))
	return nil
}

// formatQuotaHistory renders one table row per record: bucket start
// (UTC, RFC3339), scope, key, tokens, cost_usd, requests, and the
// alerts that fired ("-" when none).
func formatQuotaHistory(records []engine.QuotaHistoryRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Quota History (%d record(s)):\n", len(records))
	fmt.Fprintf(&b, "%-20s %-8s %-30s %10s %10s %10s  %s\n",
		"bucket_start", "scope", "key", "tokens", "cost_usd", "requests", "alerts_fired")
	for _, rec := range records {
		alerts := strings.Join(rec.AlertsFired, ",")
		if alerts == "" {
			alerts = "-"
		}
		fmt.Fprintf(&b, "%-20s %-8s %-30s %10d %10.4f %10d  %s\n",
			rec.BucketStartTime().Format(time.RFC3339), rec.Scope,
			truncateWithEllipsis(rec.Key, 30), rec.Tokens, rec.CostUSD,
			rec.Requests, alerts)
	}
	return b.String()
}
