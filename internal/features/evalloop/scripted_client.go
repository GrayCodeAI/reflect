package evalloop

import (
	"context"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// NewScriptedClient returns the deterministic backend for the normalize-label
// smoke task. It derives its edit from the tool output in the conversation.
func NewScriptedClient() engine.ChatClient { return scriptedClient{} }

type scriptedClient struct{}

const (
	readLabelID  = "read-label"
	writeLabelID = "write-label"
)

func (scriptedClient) Chat(ctx context.Context, messages []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	response := &types.RelayResponse{FinishReason: "end_turn"}
	call := types.ToolCall{ID: readLabelID, Name: "read_file", Arguments: map[string]interface{}{"path": "label.go"}}
	for i := len(messages) - 1; i >= 0; i-- {
		if len(messages[i].ToolResults) == 0 {
			continue
		}
		result := messages[i].ToolResults[len(messages[i].ToolResults)-1]
		if result.IsError {
			response.Content = "The tool failed: " + result.Content
			return response, nil
		}
		switch result.ToolUseID {
		case writeLabelID:
			response.Content = "Updated label.go to normalize labels to lowercase while preserving whitespace trimming."
			return response, nil
		case readLabelID:
			if !strings.Contains(result.Content, "strings.ToUpper(strings.TrimSpace(input))") {
				response.Content = "The expected uppercase normalization expression was absent from label.go."
				return response, nil
			}
			call.ID = writeLabelID
			call.Name = "write_file"
			call.Arguments["content"] = strings.Replace(result.Content, "strings.ToUpper(strings.TrimSpace(input))", "strings.ToLower(strings.TrimSpace(input))", 1)
		default:
			response.Content = "Unexpected tool result in normalize-label smoke task."
			return response, nil
		}
		break
	}
	response.ToolCalls = []types.ToolCall{call}
	response.FinishReason = "tool_use"
	return response, nil
}

func (c scriptedClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	response, err := c.Chat(ctx, messages, opts)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.RelayStreamEvent, 2)
	if len(response.ToolCalls) > 0 {
		ch <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &response.ToolCalls[0]}
	} else {
		ch <- types.RelayStreamEvent{Type: "content", Content: response.Content}
	}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: response.FinishReason}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}
