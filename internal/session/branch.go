package session

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// Fork creates a new session branched from the given session at the given
// message index. All messages up to and including atIndex are copied to the
// new session. If the session has a version-1 event spine, events up to the
// corresponding sequence are also forked so the child session is fully
// resumable from its own append-only log.
func Fork(sessionID string, atIndex int) (*Session, error) {
	original, err := Load(sessionID)
	if err != nil {
		return nil, fmt.Errorf("load session for fork: %w", err)
	}

	if atIndex < 0 || atIndex >= len(original.Messages) {
		return nil, fmt.Errorf("invalid fork index %d (session %s has %d messages)", atIndex, sessionID, len(original.Messages))
	}

	newID := rand.Text()

	// Determine the event sequence cutoff: map the message index to an event
	// sequence. We use the SessionEndSeed boundary if present; otherwise we
	// fork all events (the child gets a fresh seed boundary in NewSessionWithClient).
	events := forkEventsAt(original.Events, atIndex)

	forked := &Session{
		ID:                  newID,
		ParentSessionID:     sessionID,
		BranchSummary:       branchSummaryFor("fork", sessionID, fmt.Sprintf("message %d", atIndex), original.Messages[:atIndex+1]),
		generationChunksDir: original.generationChunksDir,
		WorkMode:            original.WorkMode,
		Agent:               original.Agent,
		RemoteWorkspace:     original.RemoteWorkspace,
		SpentUSD:            original.SpentUSD,
		PromptTokens:        original.PromptTokens,
		CompletionTokens:    original.CompletionTokens,
		CacheReadTokens:     original.CacheReadTokens,
		CacheWriteTokens:    original.CacheWriteTokens,
		Model:               original.Model,
		Provider:            original.Provider,
		ModelChosen:         original.ModelChosen,
		CWD:                 original.CWD,
		Name:                fmt.Sprintf("fork of %s at %d", sessionID, atIndex),
		Messages:            make([]Message, atIndex+1),
		Events:              events,
		CreatedAt:           time.Now(),
		UpdatedAt:           time.Now(),
	}

	copy(forked.Messages, original.Messages[:atIndex+1])

	if err := saveNewFork(forked); err != nil {
		return nil, fmt.Errorf("save forked session: %w", err)
	}

	return forked, nil
}

// ForkAtEvent creates a new session branched from a specific event sequence
// number in the parent's event spine. This is the DSH repair/fork seam: it
// truncates the event spine at seqCutoff and the message list at the point
// that corresponds to the last user/assistant message before that sequence.
//
// If the parent has no event spine (version-0 session), falls back to Fork
// at the message index derived from seqCutoff.
func ForkAtEvent(sessionID string, seqCutoff uint64) (*Session, error) {
	original, err := Load(sessionID)
	if err != nil {
		return nil, fmt.Errorf("load session for event-fork: %w", err)
	}

	newID := rand.Text()

	// Truncate the event spine at the requested sequence boundary.
	if len(original.Events) > 0 && seqCutoff > original.Events[len(original.Events)-1].Seq {
		return nil, fmt.Errorf("fork boundary %d exceeds the saved journal", seqCutoff)
	}
	events := truncateEventsAt(original.Events, seqCutoff)

	// Derive the message cutoff from the event spine: find the last
	// UserMessage/AssistantMsg event at or before seqCutoff and map its
	// order to a message index. If we can't correlate (version-0 or
	// events lack message ordering), fall back to all messages.
	msgCutoff := deriveMessageIndex(events)
	if msgCutoff < 0 && len(original.Events) == 0 {
		// Legacy message-only sessions have no event sequence to correlate.
		msgCutoff = len(original.Messages) - 1
	}
	if msgCutoff >= len(original.Messages) {
		msgCutoff = len(original.Messages) - 1
	}

	forked := &Session{
		ID:                  newID,
		ParentSessionID:     sessionID,
		BranchSummary:       branchSummaryFor("fork", sessionID, fmt.Sprintf("event seq %d", seqCutoff), original.Messages[:msgCutoff+1]),
		generationChunksDir: original.generationChunksDir,
		WorkMode:            original.WorkMode,
		Agent:               original.Agent,
		RemoteWorkspace:     original.RemoteWorkspace,
		SpentUSD:            original.SpentUSD,
		PromptTokens:        original.PromptTokens,
		CompletionTokens:    original.CompletionTokens,
		CacheReadTokens:     original.CacheReadTokens,
		CacheWriteTokens:    original.CacheWriteTokens,
		Model:               original.Model,
		Provider:            original.Provider,
		ModelChosen:         original.ModelChosen,
		CWD:                 original.CWD,
		Name:                fmt.Sprintf("fork of %s at event seq %d", sessionID, seqCutoff),
		Messages:            make([]Message, msgCutoff+1),
		Events:              events,
		CreatedAt:           time.Now(),
		UpdatedAt:           time.Now(),
	}

	copy(forked.Messages, original.Messages[:msgCutoff+1])

	// Emit the session end-seed so the child fork gets a seed boundary:
	// events before the marker came from the parent fork; events after
	// are live child events.
	if len(forked.Events) > 0 {
		forked.Events = forked.Events[:len(forked.Events):len(forked.Events)]
		forked.Events = append(forked.Events, eventlog.WireEvent{
			Type: eventlog.SessionEndSeed,
			Seq:  forked.Events[len(forked.Events)-1].Seq + 1,
			At:   time.Now(),
		})
	}

	if err := saveNewFork(forked); err != nil {
		return nil, fmt.Errorf("save forked session: %w", err)
	}

	return forked, nil
}

// RepairJournal validates the event spine in a saved session and, if corrupted,
// truncates at the last valid event. This is the DSH repair.ts seam: crash
// recovery that truncates to the last consistent state. It reads the raw JSONL
// file directly (bypassing Load's validation that would reject corrupt spines),
// finds the longest valid prefix, truncates, and rewrites the file atomically.
// Returns the number of events pruned (0 = no repair needed).
func RepairJournal(sessionID string) (int, error) {
	if err := ValidateID(sessionID); err != nil {
		return 0, err
	}
	if UsesGenerationStorage() {
		_, err := Load(sessionID)
		if errors.Is(err, ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	sqlite, err := SQLiteEnabled()
	if err != nil {
		return 0, err
	}
	var s *Session
	if sqlite {
		ctx := context.Background()
		db, err := openSessionDB(ctx, sessionsDir())
		if err != nil {
			return 0, err
		}
		defer func() { _ = db.Close() }()
		s, err = loadSQLiteSnapshot(ctx, db, sessionID, false)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return 0, err
		}
		if errors.Is(err, ErrNotFound) {
			return 0, nil
		}
	}
	if s == nil {
		path := jsonlPathFor(sessionID)
		if _, err := os.Stat(path + ".zstd"); err == nil {
			path += ".zstd"
		}
		s, err = readJSONLFile(path, sessionID, false)
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
	}
	if decoded, err := eventlog.DecodeWire(s.Events); err == nil {
		if rerr := eventlog.ValidateRelations(decoded); rerr != nil {
			slog.Warn("session: relational invariant violation during repair", "session", sessionID, "err", rerr)
		}
		return 0, nil
	}
	lastValid := findLastValidPrefix(s.Events)
	pruned := len(s.Events) - lastValid
	s.Events = s.Events[:lastValid]

	if err := Save(s); err != nil {
		return 0, fmt.Errorf("save repaired session: %w", err)
	}

	return pruned, nil
}

// forkEventsAt truncates a wire event spine to events that precede the message
// at atIndex. It maps message order to event sequence by counting UserMessage
// and AssistantMsg events (which carry model-visible Message payloads) and
// cutting after the atIndex-th such event. If the spine has no message-carrying
// events, all events are returned (the child gets a fresh seed boundary).
func forkEventsAt(events []eventlog.WireEvent, atIndex int) []eventlog.WireEvent {
	if len(events) == 0 {
		return nil
	}
	msgCount := 0
	cutSeq := uint64(0)
	for _, ev := range events {
		t := ev.Type
		if t == eventlog.UserMessage || t == eventlog.AssistantMsg {
			msgCount++
			if msgCount-1 <= atIndex { // 0-based: include events at indices 0..atIndex
				cutSeq = ev.Seq
			}
		}
	}
	if cutSeq == 0 {
		return nil // no correlating message event found
	}
	return truncateEventsAt(events, cutSeq)
}

// truncateEventsAt keeps events with Seq <= cutoff.
func truncateEventsAt(events []eventlog.WireEvent, cutoff uint64) []eventlog.WireEvent {
	if len(events) == 0 {
		return nil
	}
	for i, ev := range events {
		if ev.Seq > cutoff {
			if i == 0 {
				return nil
			}
			return events[:i]
		}
	}
	return events
}

// deriveMessageIndex counts model-visible message events (UserMessage,
// AssistantMsg) in the (already-truncated) event spine and returns the
// index of the last one. Returns -1 if no message events exist.
func deriveMessageIndex(events []eventlog.WireEvent) int {
	count := 0
	for _, ev := range events {
		t := ev.Type
		if t == eventlog.UserMessage || t == eventlog.AssistantMsg {
			count++
		}
	}
	if count == 0 {
		return -1
	}
	return count - 1
}

// findLastValidPrefix binary-searches for the longest prefix of events that
// passes eventlog.Validate (sequence monotonic + all types known). DecodeWire
// validates the entire slice; we progressively truncate until valid.
func findLastValidPrefix(events []eventlog.WireEvent) int {
	// Start from the full length and shrink until valid.
	for i := len(events); i > 0; i-- {
		if _, err := eventlog.DecodeWire(events[:i]); err == nil {
			return i
		}
	}
	return 0
}

// ForkSnapshotAs creates a separately resumable, named child from the
// complete recovered snapshot without consuming the source's writer revision.
func ForkSnapshotAs(original *Session, id string) (*Session, error) {
	child, writer, err := OpenForkSnapshotAs(original, id)
	defer writer.Release()
	return child, err
}

// OpenForkSnapshotAs gives a frontend exclusive ownership from the first
// publication through its next checkpoint. The caller releases the returned lock.
func OpenForkSnapshotAs(original *Session, id string) (*Session, *LockFile, error) {
	if original == nil || original.ID == id {
		return nil, nil, errors.New("fork requires a source session and a different destination ID")
	}
	writer, err := AcquireLock(id)
	if err != nil {
		return nil, nil, err
	}
	child := &Session{
		ID: id, Model: original.Model, Provider: original.Provider, ModelChosen: original.ModelChosen, Agent: original.Agent,
		WorkMode: original.WorkMode, SpentUSD: original.SpentUSD, CWD: original.CWD, RemoteWorkspace: original.RemoteWorkspace,
		PromptTokens: original.PromptTokens, CompletionTokens: original.CompletionTokens,
		CacheReadTokens: original.CacheReadTokens, CacheWriteTokens: original.CacheWriteTokens,
		ParentSessionID: original.ID,
		BranchSummary:   branchSummaryFor("fork", original.ID, "snapshot", original.Messages),
		Name:            fmt.Sprintf("fork of %s", original.ID), Messages: original.Messages, Events: original.Events,
		generationChunksDir: original.generationChunksDir,
	}
	if err := saveForkUnderLock(child); err != nil {
		writer.Release()
		return nil, nil, err
	}
	fresh, err := Load(child.ID)
	if err != nil {
		writer.Release()
		return nil, nil, err
	}
	return fresh, writer, nil
}

// branchSummaryFor builds the deterministic one-line summary persisted on
// a forked/cloned session (G10): kind, parent id, fork point, and the
// first user message preview. Pure — same inputs, same summary.
func branchSummaryFor(kind, parentID, at string, messages []Message) string {
	summary := fmt.Sprintf("%s of %s at %s", kind, parentID, at)
	if preview := sessionPreview(messages); preview != "" {
		summary += ": " + preview
	}
	return summary
}

// CloneSession creates an independent copy of a whole session under a new
// ID (G10 `/clone`). When newID is empty one is generated. The clone
// records lineage (ParentSessionID + BranchSummary) like a fork at the
// tip, and the source is never modified.
func CloneSession(id, newID string) (*Session, error) {
	original, err := Load(id)
	if err != nil {
		return nil, fmt.Errorf("load session for clone: %w", err)
	}
	if newID == "" {
		newID = rand.Text()
	}
	if err := ValidateID(newID); err != nil {
		return nil, err
	}
	if newID == id {
		return nil, fmt.Errorf("clone destination must differ from source %q", id)
	}
	child, err := ForkSnapshotAs(original, newID)
	if err != nil {
		return nil, fmt.Errorf("clone session: %w", err)
	}
	// ForkSnapshotAs stamps snapshot lineage/name for a fork; restamp as a
	// clone so pickers and /tree can tell the two apart.
	child.BranchSummary = branchSummaryFor("clone", id, "tip", original.Messages)
	child.Name = fmt.Sprintf("clone of %s", id)
	if err := Save(child); err != nil {
		return nil, fmt.Errorf("save cloned session: %w", err)
	}
	return Load(child.ID)
}

func saveNewFork(child *Session) error {
	writer, err := AcquireLock(child.ID)
	if err != nil {
		return err
	}
	defer writer.Release()
	return saveForkUnderLock(child)
}

func saveForkUnderLock(child *Session) error {
	if UsesGenerationStorage() {
		if err := prepareSessionForSave(child); err != nil {
			return err
		}
		// The empty base also guards against claiming a tombstoned ID or
		// concurrent publication by a non-locking store writer.
		return writeGeneration(context.Background(), sessionsDir(), child.ID, child, false, generationState{})
	}
	if _, err := Load(child.ID); err == nil {
		return fmt.Errorf("fork destination %q already exists", child.ID)
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	return Save(child)
}
