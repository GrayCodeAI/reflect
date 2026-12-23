package engine

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/GrayCodeAI/reflect/internal/engine/token"
	"github.com/GrayCodeAI/reflect/internal/reflecterr"
	"github.com/GrayCodeAI/reflect/internal/types"
	relayengine "github.com/GrayCodeAI/relay/engine"
)

func (s *Session) ensurePressureTrackerLocked() *relayengine.ContextPressureTracker {
	if s.pressure == nil {
		s.pressure = relayengine.NewContextPressureTracker(s.ContextWindowSize())
		s.pressureSurface = 0
	}
	return s.pressure
}

func (s *Session) resetPressureTracker() {
	if s == nil {
		return
	}
	s.pressureMu.Lock()
	s.pressure = relayengine.NewContextPressureTracker(s.ContextWindowSize())
	s.pressureSurface = 0
	s.pressureMu.Unlock()
}

func (s *Session) syncSurfaceLocked(tracker *relayengine.ContextPressureTracker, curSurface int) {
	if curSurface < 0 {
		curSurface = 0
	}
	if delta := curSurface - s.pressureSurface; delta != 0 {
		tracker.ApplySurfaceDelta(delta)
		s.pressureSurface += delta
		if s.pressureSurface < 0 {
			s.pressureSurface = 0
		}
	}
}

func (s *Session) recordPressureSample(u *types.RelayUsage) {
	if s == nil || u == nil {
		return
	}
	surface := 0
	if p := s.Persistence(); p != nil {
		surface = heuristicMessageTokens(p.RawMessagesView())
	}
	s.pressureMu.Lock()
	tracker := s.ensurePressureTrackerLocked()
	s.syncSurfaceLocked(tracker, surface)
	tracker.RecordProviderUsage(relayengine.Usage{
		PromptTokens:        u.PromptTokens,
		CompletionTokens:    u.CompletionTokens,
		CacheReadTokens:     u.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens,
	})
	s.pressureMu.Unlock()
}

func (s *Session) adjustPressureDelta(deltaTokens int) {
	if s == nil || deltaTokens == 0 {
		return
	}
	s.pressureMu.Lock()
	if s.pressure != nil {
		s.pressure.ApplySurfaceDelta(deltaTokens)
		s.pressureSurface += deltaTokens
		if s.pressureSurface < 0 {
			s.pressureSurface = 0
		}
	}
	s.pressureMu.Unlock()
}

func heuristicMessageTokens(msgs []types.RelayMessage) int {
	best := token.EstimateTokens(msgs)
	if relayEst := estimateMessagesWithRelay(msgs); relayEst > best {
		best = relayEst
	}
	return best
}

// effectiveTokenCount returns the conservative active token occupancy across
// Reflect's fast token estimate, Relay's normalized message meter, and any
// provider-anchored ContextPressureTracker projection.
func (s *Session) effectiveTokenCount(msgs []types.RelayMessage) int {
	best := heuristicMessageTokens(msgs)
	if s == nil {
		return best
	}
	s.pressureMu.Lock()
	tracker := s.pressure
	if tracker != nil {
		s.syncSurfaceLocked(tracker, best)
		if projected, ok := tracker.ProjectedTokens(); ok && projected > best {
			best = projected
		}
	}
	s.pressureMu.Unlock()
	return best
}

func estimateMessagesWithRelay(msgs []types.RelayMessage) int {
	total := 0
	for i, m := range msgs {
		blocks := make([]relayengine.TokenEstimateBlock, 0, 1+len(m.ToolUse)+len(m.ToolResults))
		if m.Content != "" {
			blocks = append(blocks, relayengine.TokenEstimateBlock{
				Type: "text",
				Text: m.Content,
			})
		}
		for _, tc := range m.ToolUse {
			args := ""
			if len(tc.Arguments) > 0 {
				if raw, err := json.Marshal(tc.Arguments); err == nil {
					args = string(raw)
				}
			}
			blocks = append(blocks, relayengine.TokenEstimateBlock{
				Type:      "tool_use",
				Name:      tc.Name,
				Arguments: args,
			})
		}
		for _, tr := range m.ToolResults {
			blocks = append(blocks, relayengine.TokenEstimateBlock{
				Type: "tool_result",
				Text: tr.Content,
			})
		}
		total += relayengine.EstimateMessageTokens(relayengine.TokenEstimateMessage{
			Seq:     int64(i + 1),
			Role:    m.Role,
			Content: blocks,
		})
	}
	return total
}

func formatStreamErrorChain(err error) string {
	if err == nil {
		return ""
	}
	return reflecterr.Reason(cmp.Or(relayengine.ErrorChain(err), err.Error()))
}

func (s *Session) tryImageOffloadRecovery(ctx context.Context, err error, alreadyRetried bool) bool {
	if s == nil || err == nil || alreadyRetried {
		return false
	}
	snap := relayengine.NormalizeFailure(err)
	if snap.OffloadImages <= 0 {
		return false
	}
	res := s.offloadExactOldestImages(ctx, snap.OffloadImages)
	return res.OffloadedCount > 0
}
