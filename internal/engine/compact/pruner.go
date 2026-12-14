package compact

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// DefaultPruneMarker replaces removed middle spans in over-budget tool results.
const DefaultPruneMarker = "\n\n[... tool result middle pruned ...]\n\n"

// ToolResultPruneConfig configures deterministic head/middle/tail pruning for
// oversized tool outputs while keeping heads and tails readable.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-compaction-tool-result-pruner.
type ToolResultPruneConfig struct {
	ThresholdChars int
	HeadChars      int
	TailChars      int
	Marker         string
}

// DefaultToolResultPruneConfig returns DSH's coding-agent defaults.
func DefaultToolResultPruneConfig() ToolResultPruneConfig {
	return ToolResultPruneConfig{
		ThresholdChars: 8192,
		HeadChars:      4096,
		TailChars:      1024,
		Marker:         DefaultPruneMarker,
	}
}

// Resolve validates and normalizes pruning budgets against marker length.
func (c ToolResultPruneConfig) Resolve() (ToolResultPruneConfig, error) {
	resolved := c
	if resolved.Marker == "" {
		resolved.Marker = DefaultPruneMarker
	}
	if resolved.ThresholdChars == 0 && resolved.HeadChars == 0 && resolved.TailChars == 0 {
		defaults := DefaultToolResultPruneConfig()
		resolved.ThresholdChars = defaults.ThresholdChars
		resolved.HeadChars = defaults.HeadChars
		resolved.TailChars = defaults.TailChars
	}
	if resolved.ThresholdChars <= 0 {
		return ToolResultPruneConfig{}, fmt.Errorf("ToolResultPruneConfig: thresholdChars (%d) must be positive", resolved.ThresholdChars)
	}
	if resolved.HeadChars < 0 || resolved.TailChars < 0 {
		return ToolResultPruneConfig{}, fmt.Errorf("ToolResultPruneConfig: headChars (%d) and tailChars (%d) must be non-negative", resolved.HeadChars, resolved.TailChars)
	}
	emitted := resolved.HeadChars + utf8.RuneCountInString(resolved.Marker) + resolved.TailChars
	if emitted > resolved.ThresholdChars {
		return ToolResultPruneConfig{}, fmt.Errorf("ToolResultPruneConfig: headChars + marker + tailChars (%d) exceeds thresholdChars (%d)", emitted, resolved.ThresholdChars)
	}
	return resolved, nil
}

// ToolResultPruneStats summarizes one pass over message history.
type ToolResultPruneStats struct {
	PrunedResults int
	RunesRemoved  int
}

// PruneToolResultText deterministically removes the middle of text exceeding
// ThresholdChars measured in Unicode code points, keeping HeadChars and TailChars.
func PruneToolResultText(text string, cfg ToolResultPruneConfig) (pruned string, runesRemoved int, changed bool, err error) {
	resolved, err := cfg.Resolve()
	if err != nil {
		return text, 0, false, err
	}
	if strings.Contains(text, resolved.Marker) {
		return text, 0, false, nil
	}
	runes := []rune(text)
	total := len(runes)
	if total <= resolved.ThresholdChars {
		return text, 0, false, nil
	}
	tailStart := total - resolved.TailChars
	if tailStart < resolved.HeadChars {
		tailStart = resolved.HeadChars
	}
	out := string(runes[:resolved.HeadChars]) + resolved.Marker + string(runes[tailStart:])
	after := utf8.RuneCountInString(out)
	if after >= total || after > resolved.ThresholdChars {
		return text, 0, false, fmt.Errorf("tool-result prune: replacement must shrink below threshold (before=%d after=%d)", total, after)
	}
	return out, total - after, true, nil
}

// PruneToolResultMessages performs a non-destructive copy over msgs replacing any
// over-budget ToolResult content with its head/marker/tail form.
func PruneToolResultMessages(msgs []types.RelayMessage, cfg ToolResultPruneConfig) ([]types.RelayMessage, ToolResultPruneStats, error) {
	resolved, err := cfg.Resolve()
	if err != nil {
		return msgs, ToolResultPruneStats{}, err
	}
	var out []types.RelayMessage
	var stats ToolResultPruneStats
	for i, m := range msgs {
		if len(m.ToolResults) == 0 {
			if out != nil {
				out[i] = m
			}
			continue
		}
		var newResults []types.ToolResult
		for j, tr := range m.ToolResults {
			if tr.Content == "[Old tool result content cleared]" {
				if newResults != nil {
					newResults[j] = tr
				}
				continue
			}
			pruned, removed, changed, perr := PruneToolResultText(tr.Content, resolved)
			if perr != nil {
				return msgs, stats, perr
			}
			if changed {
				if newResults == nil {
					newResults = make([]types.ToolResult, len(m.ToolResults))
					copy(newResults, m.ToolResults)
				}
				newResults[j].Content = pruned
				stats.PrunedResults++
				stats.RunesRemoved += removed
			}
		}
		if newResults != nil {
			if out == nil {
				out = make([]types.RelayMessage, len(msgs))
				copy(out, msgs)
			}
			out[i].ToolResults = newResults
		}
	}
	if out == nil {
		return msgs, stats, nil
	}
	return out, stats, nil
}
