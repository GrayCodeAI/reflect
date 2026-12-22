package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
)

// textChunk is a session/update carrying text.
func textChunk(kind, text string) map[string]any {
	return map[string]any{
		"sessionUpdate": kind,
		"content":       map[string]any{"type": "text", "text": text},
	}
}

func toolOutput(text string) []any {
	return []any{map[string]any{
		"type":    "content",
		"content": map[string]any{"type": "text", "text": text},
	}}
}

// toolCall is the session/update announcing a tool call. input must already
// be redacted.
func toolCall(id, name, summary, status, cwd string, input map[string]any) map[string]any {
	title := name
	if summary != "" {
		title += ": " + summary
	}
	kind := toolCallKind(name)
	update := map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    id,
		"title":         title,
		"kind":          kind,
		"status":        status,
		// The bare name, for clients with their own view of known tools.
		"_meta": map[string]any{"tool_name": name},
	}
	if len(input) > 0 {
		update["rawInput"] = input
	}
	if path := toolPath(kind, cwd, input); path != "" {
		update["locations"] = []any{map[string]any{"path": path}}
	}
	return update
}

// toolPath is the absolute path of the file a read, edit or delete is about.
func toolPath(kind, cwd string, input map[string]any) string {
	if kind != "read" && kind != "edit" && kind != "delete" {
		return ""
	}
	for _, key := range []string{"file_path", "path", "notebook_path"} {
		if path, _ := input[key].(string); path != "" {
			// Redaction shortens the home folder, and models write "~" too.
			if rest, ok := strings.CutPrefix(path, "~/"); ok {
				home, err := os.UserHomeDir()
				if err != nil {
					return ""
				}
				path = filepath.Join(home, rest)
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(cwd, path)
			}
			return path
		}
	}
	return ""
}

// sessionModes is ACP v1's SessionModeState.
func sessionModes(sess *engine.Session) map[string]any {
	return map[string]any{
		"availableModes": []any{
			map[string]any{"id": "plan", "name": "Plan", "description": "Explore and plan without changing files"},
			map[string]any{"id": "act", "name": "Act", "description": "Make changes, asking for permission where needed"},
			map[string]any{"id": "review", "name": "Review", "description": "Review code without changing files"},
		},
		"currentModeId": string(sess.WorkMode()),
	}
}

// acpStopReason maps the reason a turn ended to ACP v1's StopReason.
// Checks that still fail are told in the answer itself.
func acpStopReason(reason engine.StopReason) string {
	switch reason {
	case engine.StopMaxTokens:
		return "max_tokens"
	case engine.StopTurnLimit, engine.StopUsageLimit, engine.StopLoop, engine.StopTimeout:
		return "max_turn_requests"
	case engine.StopCancelled:
		return "cancelled"
	default:
		return "end_turn"
	}
}

// replayHistory streams a stored conversation as session/update
// notifications: messages, reasoning, and tool calls with their results. It
// only reports what happened; nothing runs again.
func (s *Server) replayHistory(sessionID string, sess *engine.Session, msgs []session.Message) {
	// Results follow their calls in later messages. Some providers reuse call
	// IDs across turns, so results are matched in order.
	results := make(map[string][]session.ToolResult)
	for _, m := range msgs {
		for _, r := range m.ToolResults {
			results[r.ToolUseID] = append(results[r.ToolUseID], r)
		}
	}
	calls := make(map[string]int)
	for _, m := range msgs {
		if strings.TrimSpace(m.Thinking) != "" {
			s.sessionUpdate(sessionID, textChunk("agent_thought_chunk", m.Thinking))
		}
		text := m.Content
		if len(m.Images) > 0 {
			text = strings.TrimPrefix(text+"\n[image]", "\n")
		}
		if text != "" {
			switch m.Role {
			case "user":
				s.sessionUpdate(sessionID, textChunk("user_message_chunk", text))
			case "assistant":
				s.sessionUpdate(sessionID, textChunk("agent_message_chunk", text))
			}
		}
		for _, call := range m.ToolUse {
			n := calls[call.ID]
			calls[call.ID]++
			id := call.ID
			if n > 0 {
				id = fmt.Sprintf("%s#%d", call.ID, n+1)
			}
			status, output := "failed", "No result was recorded: the turn was interrupted."
			if n < len(results[call.ID]) {
				status, output = "completed", results[call.ID][n].Content
				if results[call.ID][n].IsError {
					status = "failed"
				}
			}
			input, summary := sess.Tools().RedactedInput(call.Name, call.Arguments)
			update := toolCall(id, call.Name, summary, status, sess.WorkingDir(), input)
			update["content"] = toolOutput(output)
			s.sessionUpdate(sessionID, update)
		}
	}
}
