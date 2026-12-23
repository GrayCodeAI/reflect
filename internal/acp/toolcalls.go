package acp

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// callIDs gives each tool call of a session its own ID, as ACP requires.
// Providers only make theirs unique within one answer, and some repeat them.
// The first call keeps the provider's ID, later ones get a number after it.
type callIDs struct {
	used map[string]int
	// open maps a provider's ID to the client's ID of the unfinished call.
	open map[string]string
}

func (c *callIDs) unique(id string) string {
	id = cmp.Or(id, "call")
	if c.used == nil {
		c.used = make(map[string]int)
	}
	c.used[id]++
	if n := c.used[id]; n > 1 {
		return fmt.Sprintf("%s#%d", id, n)
	}
	return id
}

// begin returns the client's ID for an unfinished call and whether the client
// has yet to see it.
func (c *callIDs) begin(id string) (string, bool) {
	if shown, ok := c.open[id]; ok {
		return shown, false
	}
	if c.open == nil {
		c.open = make(map[string]string)
	}
	c.open[id] = c.unique(id)
	return c.open[id], true
}

// end returns the client's ID of a call that finished, or false when the
// client never saw it.
func (c *callIDs) end(id string) (string, bool) {
	shown, ok := c.open[id]
	delete(c.open, id)
	return shown, ok
}

// earlierCalls counts the IDs a restored session already used. The journal
// also has the calls that compaction removed from the conversation.
func earlierCalls(sess *engine.Session) map[string]int {
	used := make(map[string]int)
	if journal := sess.Persistence().Journal(); journal != nil {
		for _, event := range journal.OfType(eventlog.AssistantMsg) {
			if m, ok := event.Data.(eventlog.Message); ok {
				for _, call := range m.ToolUse {
					used[call.ID]++
				}
			}
		}
	}
	kept := make(map[string]int)
	for _, m := range sess.RawMessages() {
		for _, call := range m.ToolUse {
			kept[call.ID]++
		}
	}
	for id, n := range kept {
		used[id] = max(used[id], n)
	}
	return used
}

// sessionCalls is what the client was told about a session's tool calls. The
// engine asks for permission on its own goroutine, so a request can overtake
// the event that announces its call; whichever is first shows the call.
type sessionCalls struct {
	mu  sync.Mutex
	ids callIDs
}

// showCall announces an unfinished call once. It returns the client's ID.
func (s *Server) showCall(sessionID string, as *acpSession, id, name, summary, status string, input map[string]any) string {
	as.calls.mu.Lock()
	defer as.calls.mu.Unlock()
	callID, fresh := as.calls.ids.begin(id)
	if fresh {
		s.sessionUpdate(sessionID, toolCall(callID, name, summary, status, as.sess.WorkingDir(), input))
	} else if status == "pending" {
		s.callStatus(sessionID, callID, status)
	}
	return callID
}

func (s *Server) callStatus(sessionID, callID, status string) {
	s.sessionUpdate(sessionID, map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": callID, "status": status,
	})
}

// finishCall shows the result of a call.
func (s *Server) finishCall(sessionID string, as *acpSession, ev engine.StreamEvent) {
	var content, locations []any
	for _, change := range ev.FileChanges {
		content = append(content, fileDiff(change))
		locations = append(locations, map[string]any{"path": change.Path, "line": change.Line})
	}
	if ev.Content != "" || len(content) == 0 {
		content = append(content, toolOutput(ev.Content)...)
	}
	as.calls.mu.Lock()
	defer as.calls.mu.Unlock()
	callID, shown := as.calls.ids.end(ev.ToolID)
	update := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": callID}
	if !shown {
		// Reflect ran this itself, such as the checks after a change.
		update = toolCall(as.calls.ids.unique(ev.ToolID), ev.ToolName, "", "", as.sess.WorkingDir(), nil)
	}
	update["status"], update["content"] = toolCallStatus(ev.ToolState), content
	if len(locations) > 0 {
		update["locations"] = locations
	}
	s.sessionUpdate(sessionID, update)
}

// stopCalls ends the calls a stopped turn left without a result.
func (s *Server) stopCalls(sessionID string, as *acpSession) {
	as.calls.mu.Lock()
	defer as.calls.mu.Unlock()
	for _, callID := range as.calls.ids.open {
		s.sessionUpdate(sessionID, map[string]any{
			"sessionUpdate": "tool_call_update", "toolCallId": callID, "status": "failed",
			"content": toolOutput("Stopped before it finished."),
		})
	}
	as.calls.ids.open = nil
}

// permissionCall describes the call a permission request is about, with the
// change it would make, and shows the call as waiting.
func (s *Server) permissionCall(sessionID string, as *acpSession, req safety.PermissionRequest) map[string]any {
	call := map[string]any{"title": req.Summary, "kind": toolCallKind(req.ToolName), "status": "pending"}
	input, summary := as.sess.Tools().RedactedInput(req.ToolName, req.Args)
	if req.ToolID == "" {
		as.calls.mu.Lock()
		defer as.calls.mu.Unlock()
		call["toolCallId"] = as.calls.ids.unique("permission")
	} else {
		call["toolCallId"] = s.showCall(sessionID, as, req.ToolID, req.ToolName, summary, "pending", input)
	}
	if len(input) > 0 {
		call["rawInput"] = input
	}
	kind, cwd := toolCallKind(req.ToolName), as.sess.WorkingDir()
	if path := toolPath(kind, cwd, input); path != "" {
		call["locations"] = []any{map[string]any{"path": path}}
		if text, ok := req.Args["content"].(string); ok && kind == "edit" {
			if change, ok := as.sess.Tools().PreviewWrite(toolPath(kind, cwd, req.Args), text); ok {
				call["content"] = []any{fileDiff(change)}
			}
		}
	}
	if diffs := inputDiffs(req.ToolName, cwd, input); len(diffs) > 0 {
		call["content"] = diffs
	}
	return call
}

// fileDiff is ACP's Diff content.
func fileDiff(change engine.FileChange) map[string]any {
	diff := map[string]any{"type": "diff", "path": change.Path, "oldText": change.Old, "newText": change.New}
	if change.Created {
		diff["oldText"] = nil
	}
	return diff
}

// inputDiffs is the change an editing tool's input asks for: the replaced
// text and its replacement. It is empty for tools that name no old text.
func inputDiffs(name, cwd string, input map[string]any) []any {
	if toolCallKind(name) != "edit" {
		return nil
	}
	var diffs []any
	text := func(from map[string]any, keys ...string) (string, bool) {
		for _, key := range keys {
			if s, ok := from[key].(string); ok {
				return s, true
			}
		}
		return "", false
	}
	path := toolPath("edit", cwd, input)
	add := func(from map[string]any) {
		before, ok := text(from, "old_str", "old_string", "search")
		after, _ := text(from, "new_str", "new_string", "replace")
		if ok && path != "" && before != after {
			diffs = append(diffs, fileDiff(engine.FileChange{Path: path, Old: before, New: after}))
		}
	}
	add(input)
	for _, key := range []string{"edits", "blocks"} {
		list, _ := input[key].([]any)
		for _, item := range list {
			if edit, ok := item.(map[string]any); ok {
				add(edit)
			}
		}
	}
	if patch, ok := text(input, "patch"); ok {
		parsed, err := tool.ParsePatch(patch)
		if err != nil {
			return diffs
		}
		for _, file := range parsed.Patches() {
			target := toolPath("edit", cwd, map[string]any{"path": file.Path})
			for _, hunk := range file.Hunks {
				diffs = append(diffs, fileDiff(engine.FileChange{
					Path: target, Created: file.IsNew,
					Old: hunkText(hunk.ContextBefore, hunk.OldLines, hunk.ContextAfter),
					New: hunkText(hunk.ContextBefore, hunk.NewLines, hunk.ContextAfter),
				}))
			}
		}
	}
	return diffs
}

func hunkText(before string, lines []string, after string) string {
	parts := []string{before, strings.Join(lines, "\n"), after}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
}
