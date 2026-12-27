package session

import (
	"slices"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// RemoveLastExchanges removes up to count exchanges from the end: a prompt and
// everything that followed it, with all tool calls and results. A prompt that
// never got an answer goes alone, but there is nothing to remove as long as
// nothing was answered at all. The returned count is the number of exchanges
// removed.
func RemoveLastExchanges(messages []types.RelayMessage, count int) ([]types.RelayMessage, int) {
	removed := 0
	for i := len(messages) - 1; i >= 0 && removed < count; i-- {
		if messages[i].Role == "user" && len(messages[i].ToolResults) == 0 {
			if !slices.ContainsFunc(messages, func(m types.RelayMessage) bool { return m.Role == "assistant" }) {
				break
			}
			messages = messages[:i]
			removed++
		}
	}
	return messages, removed
}
