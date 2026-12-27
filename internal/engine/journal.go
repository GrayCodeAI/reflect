package engine

import (
	"fmt"
	"log/slog"
	"os"
	"reflect"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// SetJournal attaches the append-only session event spine to persistence. New
// model-visible appends should go through AppendUserJournaled /
// AppendAssistantJournaled so the journal and the live transcript stay in sync.
func (s *PersistenceService) SetJournal(j *eventlog.Log) {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	s.journal = j
	s.stateMu.Unlock()
}

// Journal returns the attached event spine, or nil.
func (s *PersistenceService) Journal() *eventlog.Log {
	if s == nil {
		return nil
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.journal
}

// SetWriteBehind attaches a write-behind batching controller that buffers
// journal events and flushes them in batches. Ported from DSH's
// SessionWriteBehind pattern. The write function should persist the given
// event batch to durable storage.
func (s *PersistenceService) SetWriteBehind(wb *session.WriteBehind) {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	s.writeBehind = wb
	s.stateMu.Unlock()
}

// WriteBehind returns the attached write-behind controller, or nil.
func (s *PersistenceService) WriteBehind() *session.WriteBehind {
	if s == nil {
		return nil
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.writeBehind
}

// FlushWriteBehind forces a drain of any buffered journal events through the
// write-behind controller. This is the durability barrier — call it before
// relying on persisted journal state (e.g. at session end). Returns nil if no
// write-behind is configured.
func (s *PersistenceService) FlushWriteBehind() error {
	if s == nil {
		return nil
	}
	s.stateMu.RLock()
	wb := s.writeBehind
	s.stateMu.RUnlock()
	if wb == nil {
		return nil
	}
	return wb.Flush()
}

// KeepWAL makes the session write each message to the WAL of session id, so that
// a crash does not lose what the host has not saved yet. The host holds the lock
// of that session, and after a save it calls RemoveSaved on the WAL.
func (s *Session) KeepWAL(id string) {
	p := s.Persistence()
	if p == nil {
		return
	}
	cwd := s.WorkingDir()
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	wal := session.NewSessionWAL(id, s.Model(), s.Provider(), cwd)
	p.stateMu.Lock()
	p.wal = wal
	p.stateMu.Unlock()
}

// WAL returns what KeepWAL made, or nil.
func (s *PersistenceService) WAL() *session.BatchedWAL {
	if s == nil {
		return nil
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.wal
}

// logUnsaved flushes each message before the turn advances. A completed tool
// result must survive a crash while the next model request is in flight.
func (s *PersistenceService) logUnsaved(msg types.RelayMessage) {
	wal := s.WAL()
	if wal == nil {
		return
	}
	err := wal.Append(session.FromRuntimeMessages([]types.RelayMessage{msg})[0])
	if err == nil {
		err = wal.Flush()
	}
	if err != nil {
		slog.Warn("a message would not survive a crash", "error", err)
	}
}

// AppendUserJournaled journals a user message and appends it to the transcript.
// Safe on a nil receiver.
func (s *PersistenceService) AppendUserJournaled(msg types.RelayMessage) {
	if s == nil {
		return
	}
	// A crash can leave an unanswered tool call. Preserve the original record
	// on inspection, then close only the missing calls before a new prompt.
	// Providers require one result per call. Never rerun the tool to get it.
	if msg.Role == "user" && len(msg.ToolResults) == 0 {
		for _, call := range s.pendingCalls() {
			const interrupted = "Interrupted before a result was recorded. The outcome is unknown. Inspect the effects before retrying."
			s.appendUser(types.RelayMessage{
				Role: "user", Content: interrupted,
				ToolResults: []types.ToolResult{{ToolUseID: call.ID, Content: interrupted, IsError: true}},
			})
		}
	}
	s.appendUser(msg)
}

func (s *PersistenceService) pendingCalls() []types.ToolCall {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i := len(s.messages) - 1
	for i >= 0 && len(s.messages[i].ToolResults) != 0 {
		i--
	}
	if i < 0 || len(s.messages[i].ToolUse) == 0 {
		return nil
	}
	return session.PendingCalls(session.FromRuntimeMessages(s.messages[i:]))
}

func (s *PersistenceService) appendUser(msg types.RelayMessage) {
	s.logUnsaved(msg)
	if j := s.Journal(); j != nil {
		j.AppendSurface(eventlog.UserMessage, toJournalMessage(msg), "append", 0, 0, nil)
	}
	s.mu.Lock()
	s.messages = append(s.messages, cloneSingleMessage(msg))
	s.mu.Unlock()
}

// AppendAssistantJournaled journals an assistant message and appends it to the
// transcript. Safe on a nil receiver.
func (s *PersistenceService) AppendAssistantJournaled(msg types.RelayMessage) {
	if s == nil {
		return
	}
	s.logUnsaved(msg)
	if j := s.Journal(); j != nil {
		j.AppendLiveAssistant(toJournalMessage(msg))
	}
	s.mu.Lock()
	s.messages = append(s.messages, cloneSingleMessage(msg))
	s.mu.Unlock()
}

// JournalTitle returns the deterministic, provider-free session title derived from
// the journal's model-visible message events. It is the log-backed title seam
// described in docs/plans/dsh-harness-port-plan.md Phase 3. This method
// intentionally has no LLM dependency and does NOT mutate any state; it only
// projects the existing log.
func (s *PersistenceService) JournalTitle() string {
	if s == nil || s.Journal() == nil {
		return "Untitled Session"
	}
	return eventlog.TitleFromMessages(eventlog.ProjectMessages(s.Journal().Snapshot()))
}

// JournalProjection rebuilds the conversation from the event log, omitting
// request context stored separately. The invariant checks it against
// Messages(); compactions and other non-append transcript edits are not yet
// represented as journal events, so consistency is only expected for transcripts
// built exclusively through the journaled append methods.
func (s *PersistenceService) JournalProjection() []types.RelayMessage {
	if s == nil {
		return nil
	}
	j := s.Journal()
	if j == nil {
		return nil
	}
	msgs := eventlog.ProjectTranscript(j.Snapshot())
	out := make([]types.RelayMessage, len(msgs))
	for i, m := range msgs {
		out[i] = fromJournalMessage(m)
	}
	return out
}

// Reconstructible asserts the two halves of the "model-visible ⟺ logged"
// invariant: the event spine must validate, and its projection must equal the live
// transcript. It returns nil when no journal is attached (pure in-memory mode) or
// when the invariant holds. Transcripts that have been edited outside the journaled
// append methods (compaction, branching) violate the strict equality and are
// reported; those edits gain journal events in a later phase.
func (s *PersistenceService) Reconstructible() error {
	if s == nil {
		return nil
	}
	j := s.Journal()
	if j == nil {
		return nil
	}
	if err := eventlog.Validate(j.Snapshot()); err != nil {
		return err
	}
	var live []types.RelayMessage
	s.mu.RLock()
	live = cloneMessages(s.messages)
	s.mu.RUnlock()
	proj := s.JournalProjection()
	// nil and empty transcripts are the same history; DeepEqual would
	// report a spurious mismatch after a full clear.
	if len(live) == 0 && len(proj) == 0 {
		return nil
	}
	if !reflect.DeepEqual(live, proj) {
		return fmt.Errorf("journal not reconstructible: transcript has %d messages, projection has %d", len(live), len(proj))
	}
	return nil
}

// SeedJournalMessages imports historical message-only sessions into the event
// journal, retaining tool, image and text data before the first new event.
func SeedJournalMessages(log *eventlog.Log, seed []types.RelayMessage) {
	for _, msg := range seed {
		kind := eventlog.UserMessage
		if msg.Role == "assistant" {
			kind = eventlog.AssistantMsg
		} else if len(msg.ToolResults) != 0 || msg.Role == "tool_result" {
			kind = eventlog.ToolResult
		}
		log.AppendSurface(kind, toJournalMessage(msg), "append", 0, 0, nil)
	}
}

func toJournalMessage(m types.RelayMessage) eventlog.Message {
	jm := eventlog.Message{
		Role:     m.Role,
		Content:  m.Content,
		Thinking: m.Thinking,
		Images:   append([]string(nil), m.Images...),
	}
	for _, part := range m.ContentParts {
		p := eventlog.ContentPartPayload{Type: part.Type, Text: part.Text}
		if part.ImageURL != nil {
			p.ImageURL = part.ImageURL.URL
			p.ImageDetail = part.ImageURL.Detail
		}
		if part.InputAudio != nil {
			p.AudioData = part.InputAudio.Data
			p.AudioFormat = part.InputAudio.Format
		}
		jm.ContentParts = append(jm.ContentParts, p)
	}
	for _, call := range m.ToolUse {
		jm.ToolUse = append(jm.ToolUse, eventlog.ToolCallPayload{
			ID: call.ID, Name: call.Name, Arguments: call.Arguments,
		})
	}
	for _, res := range m.ToolResults {
		jm.ToolResults = append(jm.ToolResults, eventlog.ToolResultPayload{
			ToolUseID: res.ToolUseID, Content: res.Content, IsError: res.IsError,
		})
	}
	return jm
}

func fromJournalMessage(m eventlog.Message) types.RelayMessage {
	out := types.RelayMessage{
		Role:     m.Role,
		Content:  m.Content,
		Thinking: m.Thinking,
		Images:   append([]string(nil), m.Images...),
	}
	for _, p := range m.ContentParts {
		part := types.ContentPart{Type: p.Type, Text: p.Text}
		if p.ImageURL != "" {
			part.ImageURL = &types.ImageURLPart{URL: p.ImageURL, Detail: p.ImageDetail}
		}
		if p.AudioData != "" || p.AudioFormat != "" {
			part.InputAudio = &types.InputAudioPart{Data: p.AudioData, Format: p.AudioFormat}
		}
		out.ContentParts = append(out.ContentParts, part)
	}
	for _, call := range m.ToolUse {
		out.ToolUse = append(out.ToolUse, types.ToolCall{
			ID: call.ID, Name: call.Name, Arguments: call.Arguments,
		})
	}
	for _, res := range m.ToolResults {
		out.ToolResults = append(out.ToolResults, types.ToolResult{
			ToolUseID: res.ToolUseID, Content: res.Content, IsError: res.IsError,
		})
	}
	return out
}

func cloneSingleMessage(m types.RelayMessage) types.RelayMessage {
	clones := cloneMessages([]types.RelayMessage{m})
	return clones[0]
}
