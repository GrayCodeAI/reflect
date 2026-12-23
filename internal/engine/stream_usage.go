package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

// streamUsageLedger makes one entry per request of what a provider reports while
// it answers. Claude reports the prompt when an answer starts and the rest when
// it ends, and others repeat their last report on the done event. A stream that
// is continued has an entry for every request.
type streamUsageLedger struct {
	last *types.RelayUsage
	open *types.RelayUsage // the start of a request whose end is still to come
}

// add returns the requests that this report completes.
func (l *streamUsageLedger) add(usage *types.RelayUsage, terminal bool) []*types.RelayUsage {
	if usage == nil {
		return nil
	}
	repeated := terminal && l.last != nil && *l.last == *usage
	l.last = nil
	if repeated {
		return nil
	}
	report := *usage
	if !terminal {
		same := *usage
		l.last = &same
	}
	var complete []*types.RelayUsage
	if report.PromptTokens > 0 {
		complete = l.rest()
		if report.CompletionTokens == 0 && !terminal {
			l.open = &report
			return complete
		}
	} else if start := l.open; start != nil {
		l.open = nil
		return append(complete, addUsage(start, &report))
	}
	return append(complete, &report)
}

// rest returns the request that has started and not ended, if any.
func (l *streamUsageLedger) rest() []*types.RelayUsage {
	if l.open == nil {
		return nil
	}
	start := l.open
	l.open = nil
	return []*types.RelayUsage{start}
}

// addUsage returns the sum of two reports, of which either may be missing.
func addUsage(a, b *types.RelayUsage) *types.RelayUsage {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	return &types.RelayUsage{
		PromptTokens:        a.PromptTokens + b.PromptTokens,
		CompletionTokens:    a.CompletionTokens + b.CompletionTokens,
		TotalTokens:         usageTotalTokens(a) + usageTotalTokens(b),
		CacheCreationTokens: a.CacheCreationTokens + b.CacheCreationTokens,
		CacheReadTokens:     a.CacheReadTokens + b.CacheReadTokens,
		ThinkingTokens:      a.ThinkingTokens + b.ThinkingTokens,
	}
}

func updateResolvedRoute(provider, model string, route *types.ResolvedRoute) (string, string, bool) {
	if route == nil {
		return provider, model, false
	}
	nextProvider := strings.TrimSpace(route.Provider)
	nextModel := strings.TrimSpace(route.Model)
	if nextProvider == "" {
		nextProvider = provider
	}
	if nextModel == "" {
		nextModel = model
	}
	changed := nextProvider != provider || nextModel != model
	return nextProvider, nextModel, changed
}

// recordStreamUsage updates session billing/context counters and notifies the TUI
// of a request that is over.
// Provider and model are the concrete route selected by Relay, not merely the
// user's preference, so fallback usage is attributed to the transport that ran.
// It returns this request's cost delta (0 for nil/empty usage or unpriced
// models) so the caller can attribute spend to the enclosing turn span.
func (s *Session) recordStreamUsage(ch chan<- StreamEvent, providerUsage *types.RelayUsage, provider, model, taskType string, apiStart time.Time, estimated bool) float64 {
	if emptyUsage(providerUsage) {
		return 0
	}
	s.RecordAPIUsage(providerUsage.PromptTokens, providerUsage.CompletionTokens)
	if !estimated {
		s.recordPressureSample(providerUsage)
	}
	return s.recordUsage(ch, providerUsage, provider, model, taskType, apiStart, estimated)
}

func emptyUsage(u *types.RelayUsage) bool {
	return u == nil || (u.PromptTokens <= 0 && u.CompletionTokens <= 0 && u.CacheReadTokens <= 0 && u.CacheCreationTokens <= 0)
}

// recordUsage bills a request to the session. Requests beside the
// conversation, such as the one for its title, call it directly: they say
// nothing about how full the context is.
func (s *Session) recordUsage(ch chan<- StreamEvent, providerUsage *types.RelayUsage, provider, model, taskType string, apiStart time.Time, estimated bool) float64 {
	if emptyUsage(providerUsage) {
		return 0
	}
	prompt, completion := providerUsage.PromptTokens, providerUsage.CompletionTokens
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	requestCost, priced := s.CostValue().AddRequest(model, prompt, completion, providerUsage.CacheReadTokens, providerUsage.CacheCreationTokens)
	if limits := s.LifecycleSvc().Limits(); limits != nil && !priced {
		limits.MarkUnpriced()
	}
	// CompletionTokens includes thinking, so this only counts them.
	s.CostValue().RecordThinkingTokens(providerUsage.ThinkingTokens)

	// Record this generation in the persistent usage ledger (fx `usage`
	// parity). TaskType/subagent/mission attribution enable per-helper
	// spend reports.
	if s.evalStateDir == "" {
		attrib := s.usageAttribution()
		knownCost := requestCost
		if !priced {
			knownCost = 0 // the ledger keeps no guesses
		}
		_ = usage.Append(usage.Record{
			CreatedAtMS:      apiStart.UnixMilli(),
			Model:            model,
			Provider:         provider,
			InputTokens:      prompt,
			OutputTokens:     completion,
			CacheReadTokens:  providerUsage.CacheReadTokens,
			CacheWriteTokens: providerUsage.CacheCreationTokens,
			ReasoningTokens:  providerUsage.ThinkingTokens,
			TotalCost:        knownCost,
			Unpriced:         !priced,
			TaskType:         taskType,
			SubagentID:       attrib.SubagentID,
			MissionID:        attrib.MissionID,
			SessionID:        s.SessionID(),
			ProjectKey:       attrib.QuotaProjectKey,
			WorktreePath:     attrib.WorktreePath,
		})
	}

	// P1-11 per-project/per-agent quotas: accumulate this request into the
	// persisted counters (keyed by project path, and by subagent type from
	// UsageAttribution when present). Threshold crossings alert locally —
	// stderr (slog) + TUI content event + security-log entry — with no
	// network delivery by default. No-op unless quotas are configured.
	// The project key is the attribution's canonical QuotaProjectKey when
	// set (mission workers: the source repo, not their ephemeral
	// worktree, so spend accrues to the real project); otherwise the
	// session WorkingDir() as before.
	if store := s.quotaStoreIfSet(); store != nil {
		attrib := s.usageAttribution()
		projectPath := attrib.QuotaProjectKey
		if projectPath == "" {
			projectPath = s.WorkingDir()
		}
		if alerts, qerr := store.Record(projectPath, attrib.SubagentID, prompt+completion, requestCost); qerr != nil {
			slog.Warn("usage quota record failed", "error", qerr)
		} else {
			for _, alert := range alerts {
				warnQuotaAlert(alert)
				s.recordUsageAudit("usage_quota_alert", alert.Detail)
				if ch != nil {
					ch <- StreamEvent{
						Type:    "content",
						Content: fmt.Sprintf("\n%s Usage quota alert: %s\n", icons.Alert(), alert.Detail),
					}
				}
			}
		}
	}

	s.recordUsageBudgetObservation(
		prompt+completion,
		requestCost,
		provider,
		model,
	)
	if ch != nil {
		ch <- StreamEvent{
			Type: "usage",
			Usage: &StreamUsage{
				Estimated:        estimated,
				PromptTokens:     prompt,
				CompletionTokens: completion,
				CacheReadTokens:  providerUsage.CacheReadTokens,
				CacheWriteTokens: providerUsage.CacheCreationTokens,
				Provider:         provider,
				Model:            model,
			},
		}
		if tracker := s.currentUsageTracker(); tracker != nil {
			for _, alert := range tracker.DrainAlerts() {
				ch <- StreamEvent{
					Type:    "content",
					Content: fmt.Sprintf("\n%s Usage %s: %s\n", icons.Alert(), alert.Level, alert.Message),
				}
			}
		}
	}
	return requestCost
}

func estimateStreamCompletionTokens(text string, toolCalls []types.ToolCall) int {
	n := token.CountTokensFast(text)
	for _, tc := range toolCalls {
		if b, err := json.Marshal(tc.Arguments); err == nil {
			n += token.CountTokensFast(string(b))
		}
		n += token.CountTokensFast(tc.Name)
	}
	return n
}
