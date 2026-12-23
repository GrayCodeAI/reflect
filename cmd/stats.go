package cmd

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/stats"
)

var (
	statsDays   int
	statsTop    int
	statsFormat string
	statsModels bool
)

var statsCmd = &cobra.Command{
	Use:   "stats",
	Short: "Show usage statistics and cost analytics",
	Long: `Display usage statistics from the saved sessions and the usage ledger:
sessions, messages, costs, models and how often each tool was called, over
the last days.`,
	Args: cobra.NoArgs,
	RunE: runStats,
}

func init() {
	statsCmd.Flags().IntVar(&statsDays, "days", 30, "number of days to include in statistics")
	statsCmd.Flags().IntVar(&statsTop, "top", 10, "number of top tools to display")
	statsCmd.Flags().StringVar(&statsFormat, "format", "text", "output format: text or json")
	statsCmd.Flags().BoolVar(&statsModels, "models", false, "show per-model breakdown")
	rootCmd.AddCommand(statsCmd)
}

func runStats(cmd *cobra.Command, args []string) error {
	output, err := stats.Collect(statsDays)
	if err != nil {
		return err
	}
	if statsFormat != "json" && output.Empty() {
		cmd.Println(auditTint(fmt.Sprintf("Nothing was recorded in the last %d days.", statsDays), textMuted))
		cmd.Println(auditTint("Sessions are recorded automatically when you use reflect.", textMuted))
		return nil
	}

	if statsFormat == "json" {
		data, err := json.MarshalIndent(output, "", "  ")
		if err != nil {
			return fmt.Errorf("marshaling JSON: %w", err)
		}
		cmd.Println(string(data))
		return nil
	}

	// Text output
	printStatsText(cmd, output)
	return nil
}

func printStatsText(cmd *cobra.Command, out *stats.Report) {
	w := cmd.OutOrStdout()

	_, _ = fmt.Fprintf(w, "\n")
	_, _ = fmt.Fprintf(w, "══════════════════════════════════════════════════\n")
	_, _ = fmt.Fprintf(w, "  %s\n", auditTint(fmt.Sprintf("Reflect Usage Statistics (%s)", out.Period), reflectColor))
	_, _ = fmt.Fprintf(w, "══════════════════════════════════════════════════\n")

	// Overview section
	_, _ = fmt.Fprintf(w, "\n")
	_, _ = fmt.Fprintf(w, "─── %s ───\n", auditTint("Overview", infoSky))
	_, _ = fmt.Fprintf(w, "  %s %d\n", auditTint("Sessions:", textMuted), out.TotalSessions)
	_, _ = fmt.Fprintf(w, "  %s %d\n", auditTint("Messages:", textMuted), out.TotalMessages)
	_, _ = fmt.Fprintf(w, "  %s %d\n", auditTint("Tool calls:", textMuted), out.TotalToolCalls)
	_, _ = fmt.Fprintf(w, "  %s %d\n", auditTint("Active days:", textMuted), out.ActiveDays)

	// Cost section
	_, _ = fmt.Fprintf(w, "\n")
	_, _ = fmt.Fprintf(w, "─── %s ───\n", auditTint("Cost", infoSky))
	_, _ = fmt.Fprintf(w, "  %s %s\n", auditTint("Total cost:", textMuted), auditTint(costLabel(out.TotalCostUSD, out.Unpriced), costViolet))
	_, _ = fmt.Fprintf(w, "  %s %s\n", auditTint("Avg cost/session:", textMuted), auditTint(costLabel(out.AvgCostPerSession, out.Unpriced), costViolet))
	_, _ = fmt.Fprintf(w, "  %s %s\n", auditTint("Avg cost/day:", textMuted), auditTint(costLabel(out.AvgCostPerDay, out.Unpriced), costViolet))

	// Models section
	if statsModels && len(out.Models) > 0 {
		_, _ = fmt.Fprintf(w, "\n")
		_, _ = fmt.Fprintf(w, "─── %s ───\n", auditTint("Models", infoSky))
		_, _ = fmt.Fprintf(w, "  %s\n", auditTint(fmt.Sprintf("%-30s %8s %10s", "MODEL", "REQUESTS", "COST"), textMuted))
		_, _ = fmt.Fprintf(w, "  %s\n", auditTint(fmt.Sprintf("%-30s %8s %10s", strings.Repeat("─", 30), strings.Repeat("─", 8), strings.Repeat("─", 10)), textMuted))

		// Sort models by cost descending
		type modelEntry struct {
			name string
			stat stats.Model
		}
		var models []modelEntry
		for name, stat := range out.Models {
			models = append(models, modelEntry{name, stat})
		}
		sort.Slice(models, func(i, j int) bool {
			return models[i].stat.CostUSD > models[j].stat.CostUSD
		})

		for _, m := range models {
			_, _ = fmt.Fprintf(w, "  %-30s %8d %10s\n", m.name, m.stat.Requests, auditTint(costLabel(m.stat.CostUSD, m.stat.Unpriced), costViolet))
		}
	}

	// Top Tools section
	if len(out.TopTools) > 0 {
		_, _ = fmt.Fprintf(w, "\n")
		_, _ = fmt.Fprintf(w, "─── %s ───\n", auditTint("Top Tools", infoSky))

		limit := statsTop
		if limit > len(out.TopTools) {
			limit = len(out.TopTools)
		}

		// Find max count for bar scaling
		maxCount := 0
		for i := 0; i < limit; i++ {
			if out.TopTools[i].Count > maxCount {
				maxCount = out.TopTools[i].Count
			}
		}

		barWidth := 30
		for i := 0; i < limit; i++ {
			t := out.TopTools[i]
			barLen := int(math.Round(float64(t.Count) / float64(maxCount) * float64(barWidth)))
			if barLen < 1 {
				barLen = 1
			}
			bar := strings.Repeat("█", barLen)
			_, _ = fmt.Fprintf(w, "  %-20s %s %d\n", t.Name, auditTint(bar, successTeal), t.Count)
		}
	}

	_, _ = fmt.Fprintf(w, "\n")
}
