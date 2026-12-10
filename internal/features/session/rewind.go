package session

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// Checkpoint is a restorable point in the live conversation, derived
// from RawMessages ([]types.RelayMessage) — the shape the engine
// session actually holds. This is the RawMessages-native counterpart
// of internal/session.ListCheckpoints, which operates on the durable
// store shape (session.Session.Messages) and cannot be used on the
// live engine session without bypassing its persistence service.
//
// Ordinal is the user-facing id printed by FormatCheckpointList and
// accepted by /rewind <ordinal> (it equals the checkpoint's position
// in the list). Index is the position in the RawMessages slice that
// truncation keeps through (inclusive).
type Checkpoint struct {
	Ordinal int    `json:"ordinal"`
	Index   int    `json:"index"`
	Role    string `json:"role"`
	Preview string `json:"preview"`
}

// ListCheckpoints extracts rewind-safe boundaries from raw messages,
// mirroring internal/session/rewind.go: user messages without tool
// results and assistant text responses without tool use. Tool-result
// user turns and assistant tool-call turns are not checkpoints: a
// truncation through the checkpoint (inclusive) therefore never
// splits a tool-call/result pair in a well-formed history.
func ListCheckpoints(messages []types.RelayMessage) []Checkpoint {
	var checkpoints []Checkpoint
	for i, msg := range messages {
		text := checkpointText(msg)
		if msg.Role == "user" && len(msg.ToolResults) == 0 {
			checkpoints = append(checkpoints, Checkpoint{
				Ordinal: len(checkpoints),
				Index:   i,
				Role:    "user",
				Preview: truncateCheckpointPreview(text, 80),
			})
		} else if msg.Role == "assistant" && len(msg.ToolUse) == 0 && text != "" {
			checkpoints = append(checkpoints, Checkpoint{
				Ordinal: len(checkpoints),
				Index:   i,
				Role:    "assistant",
				Preview: truncateCheckpointPreview(text, 80),
			})
		}
	}
	return checkpoints
}

// ParseCheckpointArg resolves a user-supplied /rewind argument (a
// checkpoint ordinal, optionally #-prefixed) against the checkpoint
// list. Anything that is not an in-range ordinal is an error; callers
// surface it as a usage message without mutating the conversation.
func ParseCheckpointArg(arg string, checkpoints []Checkpoint) (Checkpoint, error) {
	arg = strings.TrimSpace(arg)
	arg = strings.TrimPrefix(arg, "#")
	n, err := strconv.Atoi(arg)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("invalid checkpoint %q: want a checkpoint number from /rewind", arg)
	}
	if n < 0 || n >= len(checkpoints) {
		if len(checkpoints) == 0 {
			return Checkpoint{}, fmt.Errorf("checkpoint %d out of range: no checkpoints available", n)
		}
		return Checkpoint{}, fmt.Errorf("checkpoint %d out of range: valid 0-%d", n, len(checkpoints)-1)
	}
	return checkpoints[n], nil
}

// TruncateToCheckpoint returns the conversation truncated through the
// checkpoint (inclusive, like internal/session.RewindTo) plus the
// number of raw messages removed. After the cut, any trailing
// dangling fragment — an assistant tool-use with no following result,
// or tool results with no preceding call, possible only in an already
// malformed history since ListCheckpoints never selects such points —
// is dropped, so the result never ends mid tool pair.
func TruncateToCheckpoint(messages []types.RelayMessage, cp Checkpoint) ([]types.RelayMessage, int, error) {
	if cp.Index < 0 || cp.Index >= len(messages) {
		return nil, 0, fmt.Errorf("invalid checkpoint index %d (session has %d messages)", cp.Index, len(messages))
	}
	out := append([]types.RelayMessage(nil), messages[:cp.Index+1]...)
	for len(out) > 0 {
		last := out[len(out)-1]
		if last.Role == "assistant" && len(last.ToolUse) > 0 {
			out = out[:len(out)-1]
			continue
		}
		if last.Role == "user" && len(last.ToolResults) > 0 && !toolResultsPaired(out) {
			out = out[:len(out)-1]
			continue
		}
		break
	}
	return out, len(messages) - len(out), nil
}

// toolResultsPaired reports whether the trailing user message's tool
// results all answer tool calls in earlier assistant messages (or, for
// id-less results, whether the immediately preceding message is an
// assistant tool-use turn).
func toolResultsPaired(messages []types.RelayMessage) bool {
	last := messages[len(messages)-1]
	if len(last.ToolResults) == 0 {
		return true
	}
	calls := make(map[string]bool)
	for _, msg := range messages[:len(messages)-1] {
		for _, call := range msg.ToolUse {
			if call.ID != "" {
				calls[call.ID] = true
			}
		}
	}
	for _, result := range last.ToolResults {
		if result.ToolUseID == "" {
			if len(messages) < 2 || messages[len(messages)-2].Role != "assistant" || len(messages[len(messages)-2].ToolUse) == 0 {
				return false
			}
			continue
		}
		if !calls[result.ToolUseID] {
			return false
		}
	}
	return true
}

// ValidateToolPairs checks that every assistant tool call in the
// history is answered by a later tool result and every tool result
// answers an earlier call. A plain user turn closes the previous
// exchange (providers may reuse tool-call ids on a new turn, as
// Hydrate assumes). system/tool_result-role messages are ignored.
func ValidateToolPairs(messages []types.RelayMessage) error {
	pending := make(map[string]bool)
	for i, msg := range messages {
		if msg.Role == "user" && len(msg.ToolResults) == 0 {
			clear(pending)
		}
		for _, call := range msg.ToolUse {
			pending[call.ID] = true
		}
		for _, result := range msg.ToolResults {
			if result.ToolUseID != "" {
				if !pending[result.ToolUseID] {
					return fmt.Errorf("message %d: tool result %q has no matching tool call", i, result.ToolUseID)
				}
				delete(pending, result.ToolUseID)
			}
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("%d tool call(s) have no tool result", len(pending))
	}
	return nil
}

// DisplayCountForMessages counts the display entries Hydrate would
// produce for these raw messages (text turns, tool uses, tool
// results). The TUI uses it to trim the matching number of display
// messages after a rewind truncation — the same heuristic class
// /drop uses, since display messages also carry transient system
// notices that raw messages do not.
func DisplayCountForMessages(messages []types.RelayMessage) int {
	count := 0
	for _, msg := range messages {
		if (msg.Role == "user" || msg.Role == "assistant") && (len(msg.ToolUse) == 0 && len(msg.ToolResults) == 0 || msg.Content != "") {
			count++
		}
		count += len(msg.ToolUse)
		count += len(msg.ToolResults)
		if msg.Role == "tool_result" && len(msg.ToolResults) == 0 {
			count++
		}
	}
	return count
}

// FormatCheckpointList renders checkpoints for /rewind selection,
// mirroring internal/session.FormatCheckpointList's shape and adding
// the raw message index each ordinal truncates through.
func FormatCheckpointList(checkpoints []Checkpoint) string {
	if len(checkpoints) == 0 {
		return "No checkpoints available."
	}
	var b strings.Builder
	for _, cp := range checkpoints {
		icon := ">"
		if cp.Role == "assistant" {
			icon = "<"
		}
		b.WriteString(fmt.Sprintf("  %s [%d] %s (msg %d): %s\n", icon, cp.Ordinal, cp.Role, cp.Index, cp.Preview))
	}
	return b.String()
}

// checkpointText returns the visible text of a raw message: Content,
// falling back to joined text ContentParts (multimodal turns may
// carry text only there).
func checkpointText(msg types.RelayMessage) string {
	if msg.Content != "" {
		return msg.Content
	}
	var parts []string
	for _, part := range msg.ContentParts {
		if part.Text != "" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, " ")
}

func truncateCheckpointPreview(s string, maxLen int) string {
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s)
	runes := []rune(clean)
	if len(runes) <= maxLen {
		return clean
	}
	keep := maxLen - 3
	if keep < 0 {
		keep = 0
	}
	return string(runes[:keep]) + "..."
}
