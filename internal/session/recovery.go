package session

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

// ─────────────────────────────────────────────────────────────────────────────
// ConversationRecovery — detects interrupted sessions and offers to resume
// them with full context restoration.
// ─────────────────────────────────────────────────────────────────────────────

// InterruptionType classifies what was happening when the session stopped.
type InterruptionType string

const (
	InterruptionNone          InterruptionType = "none"
	InterruptionMidTool       InterruptionType = "mid_tool"       // tool was executing
	InterruptionMidResponse   InterruptionType = "mid_response"   // assistant was writing a response
	InterruptionAwaitingInput InterruptionType = "awaiting_input" // waiting for user input
	InterruptionToolError     InterruptionType = "tool_error"     // tool execution failed
	InterruptionPermissionAsk InterruptionType = "permission_ask" // waiting for permission approval
)

// RecoveryCandidate represents an interrupted session that can be resumed.
type RecoveryCandidate struct {
	SessionID       string
	CWD             string
	Model           string
	Provider        string
	Interruption    InterruptionType
	LastToolName    string
	LastToolID      string
	MessageCount    int
	LastActivity    time.Time
	UnresolvedTools []string // names of calls without a recorded result
	Age             time.Duration
}

// ScanForRecovery finds the sessions that stopped in the middle of a turn. A
// session that is open now isn't one of them.
func ScanForRecovery() []RecoveryCandidate {
	dir := sessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var candidates []RecoveryCandidate
	now := time.Now()

	for _, e := range entries {
		if e.IsDir() {
			continue
		}

		ext := filepath.Ext(e.Name())
		if ext != ".jsonl" && ext != ".json" && ext != ".wal" {
			continue
		}

		id := e.Name()[:len(e.Name())-len(ext)]
		if !ValidID(id) {
			continue
		}
		// Skip if we already processed this ID
		alreadySeen := false
		for _, c := range candidates {
			if c.SessionID == id {
				alreadySeen = true
				break
			}
		}
		if alreadySeen {
			continue
		}

		candidate := analyzeSessionForRecovery(id, now)
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}

	// Sort by last activity, most recent first
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].LastActivity.After(candidates[j].LastActivity)
	})

	return candidates
}

// analyzeSessionForRecovery loads a session and checks for interruption signs.
func analyzeSessionForRecovery(id string, now time.Time) *RecoveryCandidate {
	s, _, err := loadWithWAL(id)
	if err != nil {
		return nil
	}

	if len(s.Messages) == 0 {
		return nil
	}

	candidate := &RecoveryCandidate{
		SessionID:    s.ID,
		CWD:          s.CWD,
		Model:        s.Model,
		Provider:     s.Provider,
		MessageCount: len(s.Messages),
		LastActivity: s.UpdatedAt,
		Age:          now.Sub(s.UpdatedAt),
	}

	// Find unresolved tool calls
	unresolved := findUnresolvedTools(s.Messages)
	candidate.UnresolvedTools = unresolved

	candidate.Interruption, candidate.LastToolName, candidate.LastToolID = s.interruption()
	if candidate.Interruption == InterruptionNone {
		return nil
	}
	lock, err := AcquireLock(id)
	if err != nil {
		return nil // it is working
	}
	lock.Release()
	return candidate
}

// interruption says what the session was doing when it stopped, and
// InterruptionNone if its last turn came to an end.
func (s *Session) interruption() (kind InterruptionType, toolName, toolID string) {
	kind, toolName, toolID = classifyInterruption(s.Messages)
	if kind == InterruptionMidTool || kind == InterruptionToolError {
		return kind, toolName, toolID
	}
	if open, _ := HasInterruptedTurn(s.Events); open {
		if kind == InterruptionNone {
			kind = InterruptionMidResponse
		}
		return kind, toolName, toolID
	}
	// A crash can leave messages that the event log lacks. Whether the last
	// answer among them is whole, nobody knows.
	events, err := eventlog.DecodeWire(s.Events)
	logged := err == nil && len(events) > 0 && len(eventlog.ProjectTranscript(events)) >= len(s.Messages)
	if logged || kind == InterruptionMidResponse {
		return InterruptionNone, "", ""
	}
	return kind, toolName, toolID
}

// PendingCalls returns calls still missing a result from the final tool batch.
// Match within the batch because providers can reuse IDs on later turns.
func PendingCalls(messages []Message) []ToolCall {
	i := len(messages) - 1
	for i >= 0 && len(messages[i].ToolResults) > 0 {
		i--
	}
	if i < 0 || messages[i].Role != "assistant" || len(messages[i].ToolUse) == 0 {
		return nil
	}
	resolved := make(map[string]int)
	for _, msg := range messages[i+1:] {
		for _, result := range msg.ToolResults {
			resolved[result.ToolUseID]++
		}
	}
	var pending []ToolCall
	for _, call := range messages[i].ToolUse {
		if resolved[call.ID] == 0 {
			pending = append(pending, call)
		} else {
			resolved[call.ID]--
		}
	}
	return pending
}

// RecoveryWarning contains no tool arguments or untrusted model output.
func (s *Session) RecoveryWarning() string {
	if s == nil || len(PendingCalls(s.Messages)) == 0 {
		return ""
	}
	return "Interrupted tool call. The outcome is unknown. Inspect the workspace and any external effects before retrying."
}

func findUnresolvedTools(messages []Message) []string {
	var names []string
	for i, msg := range messages {
		if len(msg.ToolUse) == 0 {
			continue
		}
		end := i + 1
		for end < len(messages) && len(messages[end].ToolResults) > 0 {
			end++
		}
		for _, call := range PendingCalls(messages[i:end]) {
			names = append(names, call.Name)
		}
	}
	return names
}

// classifyInterruption determines what was happening when the session stopped.
func classifyInterruption(messages []Message) (InterruptionType, string, string) {
	if len(messages) == 0 {
		return InterruptionNone, "", ""
	}

	last := messages[len(messages)-1]

	// Check for unresolved tool calls first
	unresolved := PendingCalls(messages)

	switch last.Role {
	case "assistant":
		if len(last.ToolUse) > 0 {
			// Assistant called tools — check if results are missing
			if len(unresolved) > 0 {
				lastTool := unresolved[0]
				return InterruptionMidTool, lastTool.Name, lastTool.ID
			}
			// All tools resolved but last message is assistant with tool calls
			// This means it was about to generate a response
			return InterruptionMidResponse, "", ""
		}
		if last.Content != "" {
			// Assistant was writing text response
			return InterruptionMidResponse, "", ""
		}
	case "user":
		if len(last.ToolResults) > 0 {
			// User message is a tool result — check if more tools are pending
			if len(unresolved) > 0 {
				return InterruptionToolError, unresolved[0].Name, unresolved[0].ID
			}
			// Tool result delivered, assistant should respond
			return InterruptionAwaitingInput, "", ""
		}
		// Regular user message — session was waiting for assistant
		return InterruptionAwaitingInput, "", ""
	}

	return InterruptionNone, "", ""
}

// RecoverInterrupted moves what crashed sessions left in their WALs into their
// session files. It skips the session named by except and any session that is
// open elsewhere, and keeps each WAL that it could not save.
func RecoverInterrupted(except string) {
	for _, id := range CheckForRecovery() {
		if id == except {
			continue
		}
		writer, err := AcquireLock(id)
		if err != nil {
			continue
		}
		if err := foldWAL(id); err != nil {
			slog.Warn("session recovery failed; its WAL was kept", "session", id, "err", err)
		}
		writer.Release()
	}
}

// foldWAL moves what a crash left in the WAL into the session file. The caller
// holds the session's lock.
func foldWAL(id string) error {
	path := filepath.Join(sessionsDir(), id+".wal")
	s, err := RecoverFromWAL(id)
	if err != nil {
		return err
	}
	if s == nil { // it has no messages
		if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	crashed, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := Save(s); err != nil {
		return err
	}
	// The latest session is the one with the newest file. Recovery is not use.
	for _, compressed := range []bool{false, true} {
		_ = os.Chtimes(jsonlPathForCompressed(id, compressed), crashed.ModTime(), crashed.ModTime())
	}
	return os.Remove(path)
}

// loadWithWAL loads a session including what a crash left in its WAL, and
// reports whether there was any.
func loadWithWAL(id string) (s *Session, recovered bool, err error) {
	s, err = RecoverFromWAL(id)
	if err != nil || s != nil {
		return s, s != nil, err
	}
	s, err = Load(id)
	return s, false, err
}

// ResumeSession recovers a closed session under the same writer lock as the
// interactive clients. A live writer still owns its unsaved journal.
func ResumeSession(sessionID string) (*Session, string, error) {
	lock, err := AcquireExistingLock(sessionID)
	if err != nil {
		return nil, "", fmt.Errorf("cannot recover session %s: %w", sessionID, err)
	}
	defer lock.Release()
	return LoadRecovered(sessionID)
}

// LoadRecovered reads the saved record and summarizes interruptions. The
// caller already acquired the session through AcquireExistingLock.
func LoadRecovered(sessionID string) (*Session, string, error) {
	s, err := Load(sessionID)
	if err != nil {
		return nil, "", fmt.Errorf("cannot load session %s: %w", sessionID, err)
	}

	if len(s.Messages) == 0 {
		return nil, "", fmt.Errorf("session %s has no messages", sessionID)
	}

	var recoveryNotes []string

	// Identify older calls with no recorded results.
	orphaned := findOrphanedToolUses(s.Messages)
	if len(orphaned) > 0 {
		recoveryNotes = append(recoveryNotes, fmt.Sprintf("Found %d orphaned tool call(s) without results", len(orphaned)))
	}

	// Detect interrupted turns
	interruption, toolName, _ := s.interruption()
	if interruption != InterruptionNone {
		switch interruption {
		case InterruptionMidTool:
			recoveryNotes = append(recoveryNotes, fmt.Sprintf("Session interrupted during %s execution", toolName))
		case InterruptionMidResponse:
			recoveryNotes = append(recoveryNotes, "Session interrupted while assistant was responding")
		case InterruptionToolError:
			recoveryNotes = append(recoveryNotes, "Session stopped before all tool results were recorded")
		case InterruptionPermissionAsk:
			recoveryNotes = append(recoveryNotes, "Session was waiting for permission approval")
		}
	}

	note := "Session recovered"
	if len(recoveryNotes) > 0 {
		note += ": " + strings.Join(recoveryNotes, "; ")
	}

	s.UpdatedAt = time.Now()
	return s, note, nil
}

// findOrphanedToolUses returns tool_use blocks that have no matching tool_result
// and are not part of the last assistant message (i.e., truly orphaned).
func findOrphanedToolUses(messages []Message) []string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" {
			return findUnresolvedTools(messages[:i])
		}
	}
	return nil
}

// FormatRecoveryCandidates formats recovery candidates for display.
func FormatRecoveryCandidates(candidates []RecoveryCandidate) string {
	if len(candidates) == 0 {
		return "No interrupted sessions found."
	}

	var b strings.Builder
	b.WriteString("Interrupted sessions (reflect recover <id> to resume):\n")
	b.WriteString(strings.Repeat("─", 60) + "\n")

	for i, c := range candidates {
		var status string
		switch c.Interruption {
		case InterruptionMidTool:
			status = fmt.Sprintf(icons.Bolt()+" interrupted: %s", c.LastToolName)
		case InterruptionMidResponse:
			status = icons.Bolt() + " interrupted: mid-response"
		case InterruptionToolError:
			status = icons.Bolt() + " interrupted: tool error"
			if c.LastToolName != "" {
				status = fmt.Sprintf(icons.Bolt()+" interrupted: %s (outcome unknown)", c.LastToolName)
			}
		case InterruptionAwaitingInput:
			status = icons.Pause() + " awaiting input"
		default:
			status = icons.CheckBold() + " complete"
		}

		age := formatAge(c.Age)
		b.WriteString(fmt.Sprintf("%d. [%s] %s\n", i+1, c.SessionID, status))
		b.WriteString(fmt.Sprintf("   %s · %d msgs · %s\n\n", c.CWD, c.MessageCount, age))
	}

	return b.String()
}
