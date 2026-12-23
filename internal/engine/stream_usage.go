package engine

import (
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

// streamUsageLedger prevents providers that repeat their final usage on the
// done event from being billed twice. Distinct usage events are preserved so
// multi-request continuation streams still account for every provider call.
type streamUsageLedger struct {
	lastUsageEvent *types.RelayUsage
}

func (l *streamUsageLedger) shouldRecord(usage *types.RelayUsage, terminal bool) bool {
	if usage == nil {
		return false
	}
	if terminal {
		duplicate := equalStreamUsage(l.lastUsageEvent, usage)
		l.lastUsageEvent = nil
		return !duplicate
	}
	l.lastUsageEvent = cloneStreamUsage(usage)
	return true
}

func (l *streamUsageLedger) reset() {
	l.lastUsageEvent = nil
}

func equalStreamUsage(a, b *types.RelayUsage) bool {
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func cloneStreamUsage(usage *types.RelayUsage) *types.RelayUsage {
	if usage == nil {
		return nil
	}
	cloned := *usage
	return &cloned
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

// recordStreamUsage updates session billing/context counters and notifies the TUI.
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
	costBefore := s.CostValue().Total()
	s.CostValue().AddForModel(model, prompt, completion)
	// Counters-only cache/thinking feeding: Relay PromptTokens already
	// includes cache reads/writes and CompletionTokens includes thinking,
	// so these splits update the reporting counters (cost snapshot, ATIF,
	// ledger) without changing the billed total computed above.
	s.CostValue().RecordCacheTokens(providerUsage.CacheReadTokens, providerUsage.CacheCreationTokens)
	s.CostValue().RecordThinkingTokens(providerUsage.ThinkingTokens)
	requestCost := s.CostValue().Total() - costBefore

	// Record this generation in the persistent usage ledger (fx `usage`
	// parity). TaskType/subagent/mission attribution enable per-helper
	// spend reports.
	if s.evalStateDir == "" {
		attrib := s.usageAttribution()
		_ = usage.Append(usage.Record{
			CreatedAtMS:      apiStart.UnixMilli(),
			Model:            model,
			Provider:         provider,
			InputTokens:      prompt,
			OutputTokens:     completion,
			CacheReadTokens:  providerUsage.CacheReadTokens,
			CacheWriteTokens: providerUsage.CacheCreationTokens,
			ReasoningTokens:  providerUsage.ThinkingTokens,
			TotalCost:        requestCost,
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
