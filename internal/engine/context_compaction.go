package engine

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// CompactionEvent describes a completed context compaction.
type CompactionEvent struct {
	Strategy     string
	TokensBefore int
	TokensAfter  int
	Manual       bool
}

// OnCompaction is invoked after compaction (TUI, logging, etc.).
type OnCompaction func(CompactionEvent)

// PersistID is the on-disk session id under Reflect's user state sessions dir.
// Set from the TUI when a chat session is created or resumed.
func (s *Session) SetPersistID(id string) {
	if s == nil {
		return
	}
	if p := s.Persistence(); p != nil {
		p.SetPersistID(id)
		p.SetCheckpointManager(nil)
	}
}

// RecordAPIUsage stores the latest provider prompt/completion token counts.
func (s *Session) RecordAPIUsage(prompt, completion int) {
	if s == nil {
		return
	}
	if p := s.Persistence(); p != nil {
		p.SetTokenUsage(prompt, completion)
	}
}

// LastPromptTokens returns the most recent API prompt token count (0 if unknown).
func (s *Session) LastPromptTokens() int {
	if s == nil {
		return 0
	}
	if p := s.Persistence(); p != nil {
		return p.LastPromptTokens()
	}
	return 0
}

// ContextUsedTokens returns API prompt tokens when available, else an estimate.
func (s *Session) ContextUsedTokens() int {
	if p := s.LastPromptTokens(); p > 0 {
		return p
	}
	persist := s.Persistence()
	if persist == nil {
		return 0
	}
	msgs := persist.RawMessages()
	count := len(msgs)
	var lastLen int
	if count > 0 {
		lastLen = len(msgs[count-1].Content)
	}

	if cache, cachedCount, cachedLen := persist.TokenEstimateCache(); cachedCount == count && cachedLen == lastLen && cache > 0 {
		return cache
	}

	est := token.EstimateTokens(msgs)
	persist.SetTokenEstimateCache(est, count, lastLen)

	return est
}

func (s *Session) notifyCompaction(ev CompactionEvent) {
	if s == nil {
		return
	}
	if fn := s.Persistence().OnCompaction(); fn != nil {
		fn(ev)
	}
	s.saveCompactionCheckpoint()
}

func (s *Session) saveCompactionCheckpoint() {
	dir := s.checkpointDir()
	if dir == "" {
		return
	}
	cm := s.checkpointManager()
	if cm == nil {
		return
	}
	msgs := rawToSessionMessages(s.RawMessages())
	_, _ = cm.AutoCheckpoint(msgs, nil)
}

func (s *Session) checkpointDir() string {
	if s == nil {
		return ""
	}
	id := s.Persistence().PersistID()
	if id == "" {
		return ""
	}
	return filepath.Join(storage.SessionsDir(), id, "checkpoints")
}

func (s *Session) checkpointManager() *session.CheckpointManager {
	if s == nil {
		return nil
	}
	dir := s.checkpointDir()
	if dir == "" {
		return nil
	}
	p := s.Persistence()
	if p == nil {
		return nil
	}
	if p.CheckpointManager() == nil {
		cm := session.NewCheckpointManager(dir)
		_ = cm.Load()
		p.SetCheckpointManager(cm)
	}
	return p.CheckpointManager()
}

func rawToSessionMessages(raw []types.RelayMessage) []session.Message {
	return session.FromRuntimeMessages(raw)
}

// CompactionTombstoneEnabled reports whether compaction events carry
// tombstone pointers (segment_ids) to the persisted verbatim segment
// retaining the shadowed originals. Default ON (G20 follow-up; user intent
// given in improve3-batch-c): unset, empty, and unrecognised values enable;
// only the explicit opt-out spellings REFLECT_COMPACTION_TOMBSTONE=0|false|
// no|off (case-insensitive) disable and restore legacy byte-identical
// events. The former opt-in spellings (1|true|yes|on) remain accepted. This
// mirrors the repo's default-on env-bool convention (flags.envEnabled with
// defaultOn=true; QueueModesEnabled): an invalid value fails safe to the
// default — enabled — so a typo retains originals instead of silently
// dropping the audit link.
func CompactionTombstoneEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REFLECT_COMPACTION_TOMBSTONE"))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// compactionSegmentIDs returns the tombstone pointer slice for the most
// recent pass, or nil when tombstones are opted out
// (REFLECT_COMPACTION_TOMBSTONE=0) or no segment was persisted. Nil keeps
// the emitted facts byte-identical to legacy logs.
func (s *Session) compactionSegmentIDs() []string {
	if s == nil || !CompactionTombstoneEnabled() || s.lastCompactionSegment == "" {
		return nil
	}
	return []string{s.lastCompactionSegment}
}

// recordCompaction emits the durable compaction lifecycle trail: start →
// prune (message count) → summary (if available) → end, plus the legacy
// session.compacted event for backward compat. Ported from DSH's
// compaction.start / compaction.prune / compaction.summary / compaction.end.
// By default (G20) the prune/summary/legacy facts also carry segment_ids
// pointing at the retained verbatim segment; REFLECT_COMPACTION_TOMBSTONE=0
// opts out and restores the legacy byte-identical facts.
func (s *Session) recordCompaction(strategy string, tokensBefore, tokensAfter int, manual bool) {
	if s == nil || strategy == "" {
		return
	}
	// Content-free host event: strategy name only, never summary text.
	oteltrace.EmitHostEvent(oteltrace.CompactionEvent(strategy))
	s.notifyCompaction(CompactionEvent{
		Strategy:     strategy,
		TokensBefore: tokensBefore,
		TokensAfter:  tokensAfter,
		Manual:       manual,
	})
	if j := s.Persistence().Journal(); j != nil {
		j.AppendCompactionStart(strategy)
		// Emit compaction.prune with the message count delta if available.
		// recordCompaction is called after the pass completes, so both
		// markers are appended here as the durable trail of the lifecycle.
		msgDelta := s.lastCompactionMsgDelta
		segmentIDs := s.compactionSegmentIDs()
		if msgDelta > 0 {
			if segmentIDs != nil {
				j.AppendCompactionPruneFull(eventlog.CompactionPruneFact{
					Strategy:   strategy,
					Messages:   msgDelta,
					SegmentIDs: segmentIDs,
				})
			} else {
				j.AppendCompactionPrune(strategy, msgDelta)
			}
		}
		// Emit compaction.summary if a summary text was recorded during compaction.
		if s.lastCompactionSummary != "" {
			if segmentIDs != nil {
				j.AppendCompactionSummaryFull(eventlog.CompactionSummaryFact{
					Summary:    s.lastCompactionSummary,
					SegmentIDs: segmentIDs,
				})
			} else {
				j.AppendCompactionSummary(s.lastCompactionSummary)
			}
		}
		j.AppendCompactionEnd(eventlog.CompactionEndFact{
			Strategy:     strategy,
			TokensBefore: tokensBefore,
			TokensAfter:  tokensAfter,
		})
		// Legacy session.compacted event retained for backward compat.
		j.AppendCompaction(eventlog.CompactionFact{
			Strategy:     strategy,
			TokensBefore: tokensBefore,
			TokensAfter:  tokensAfter,
			Manual:       manual,
			SegmentIDs:   segmentIDs,
		})
	}
}
