package engine

import (
	"context"
	"os"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"
	"github.com/GrayCodeAI/reflect/internal/types"
)

const (
	maxContextMessages = 100 // auto-compact threshold
	maxRecoveryRetries = 3   // max_tokens recovery attempts

	// compactBoundaryKeepEnd is the number of trailing messages preserved by
	// boundary-aware truncation (compact).
	compactBoundaryKeepEnd = 16
	// smartCompactKeepEnd is the number of trailing messages preserved by
	// summary-based compaction (smartCompact and its variants).
	smartCompactKeepEnd = 10
)

// Compact reduces conversation history using boundary-aware truncation.
// Accepts ctx for cancellation and timeout control; if nil, defaults to context.Background.
// Preserves tool_use/tool_result pairs during compaction.
func (s *Session) Compact(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.compact(ctx)
}

// SmartCompact reduces conversation history using LLM-generated summaries.
// Accepts ctx for cancellation and timeout control; if nil, defaults to context.Background.
func (s *Session) SmartCompact(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.smartCompact(ctx)
}

// compact removes older messages while preserving tool_use/tool_result pairing.
func (s *Session) compact(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	keepEnd := compactBoundaryKeepEnd
	if pinned := s.Persistence().PinnedMessages(); pinned > keepEnd {
		keepEnd = pinned
	}
	// Single immutable snapshot for the whole method: repeated RawMessages()
	// calls deep-clone each time (O(n²) on long transcripts) and can observe
	// different states while a concurrent AddUser appends (TOCTOU).
	raw := s.Persistence().RawMessages()
	if len(raw) <= keepEnd+4 || ctx.Err() != nil {
		return
	}
	// Keep the first 4 messages, and all results of the last call among them.
	cutStart := 4
	for cutStart < len(raw) && len(raw[cutStart].ToolResults) > 0 {
		cutStart++
	}
	rest := raw[cutStart:]
	cut, tail := s.keptTail(rest, keepEnd)
	if cut == 0 {
		return // nothing to compact
	}

	// Tombstone retention (G20): persist the dropped range verbatim unless
	// REFLECT_COMPACTION_TOMBSTONE=0 opts out (default on), matching the
	// smart path's pointer emission.
	if CompactionTombstoneEnabled() {
		s.persistCompactionSegment(rest[:cut])
	}

	keep := make([]types.RelayMessage, 0, cutStart+1+len(tail))
	keep = append(keep, raw[:cutStart]...)
	keep = append(keep, types.RelayMessage{
		Role:    "user",
		Content: "[Earlier conversation compacted to save context.]",
	})
	keep = append(keep, tail...)
	s.Persistence().ApplyCompaction(keep, len(raw))
}

// keptTail returns the messages compaction leaves as they are, and the index
// they start at: the last keep messages, and more if those start with tool
// results, since providers reject a result without its call. An older request
// that the agent still works on goes first. A summary of a task is not the task.
func (s *Session) keptTail(raw []types.RelayMessage, keep int) (int, []types.RelayMessage) {
	start := compact.AdjustIndexToPreserveAPIInvariants(raw, len(raw)-keep)
	tail := raw[start:]
	for i := len(raw) - 1; i >= 0; i-- {
		if s.isRunPrompt(raw[i]) {
			if i < start {
				tail = append([]types.RelayMessage{raw[i]}, tail...)
			}
			break
		}
	}
	return start, tail
}

// isRunPrompt reports whether msg is the request the agent works on.
func (s *Session) isRunPrompt(msg types.RelayMessage) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.runPrompt != "" && isPrompt(msg) && msg.Content == s.runPrompt
}

func isPrompt(msg types.RelayMessage) bool {
	return msg.Role == "user" && len(msg.ToolResults) == 0
}

func lastPrompt(raw []types.RelayMessage) string {
	for i := len(raw) - 1; i >= 0; i-- {
		if isPrompt(raw[i]) {
			return raw[i].Content
		}
	}
	return ""
}

// readFileContent reads a file from disk and returns its content as a string.
// Used by the self-review snapshot in stream_tool_exec.go to capture
// pre-edit file state.
func readFileContent(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path provided by caller via tool/task parameters, inherent to this dev CLI's file operations
	if err != nil {
		return "", err
	}
	return string(data), nil
}
