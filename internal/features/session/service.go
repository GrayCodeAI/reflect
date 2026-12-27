// Package session owns the application-level session persistence seam.
//
// The lower-level session package owns the file format and recovery
// algorithms. This package owns the boundary between a live runtime
// conversation and the durable session record, including the conversation-arc
// sidecar. CLI and TUI code should depend on this package instead of building
// persistence records itself.
package session

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/conversationarc"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	store "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// Snapshot is the persistence boundary for a live conversation.
type Snapshot struct {
	ID       string
	Model    string
	Provider string
	WorkMode string
	SpentUSD float64
	// Token splits accumulated by the live session, persisted beside
	// SpentUSD so ATIF `--session` exports carry them. Zero means the
	// caller did not supply splits; Save's max-merge then preserves
	// whatever is already stored.
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	Messages         []types.RelayMessage
	Events           []eventlog.WireEvent
	Created          time.Time
	Arc              *conversationarc.Arc
	// Lock is the session's lock if the caller keeps it between saves. Save
	// takes the lock for itself otherwise.
	Lock *store.LockFile
	// WAL loses what this snapshot has when that is saved. Mark is WAL.Mark(),
	// taken before Messages.
	WAL  *store.BatchedWAL
	Mark uint64
}

// Persistent converts a live snapshot into the durable session representation.
func (s Snapshot) Persistent() *store.Session {
	created := s.Created
	if created.IsZero() {
		created = time.Now()
	}
	return &store.Session{
		ID:               s.ID,
		Model:            s.Model,
		Provider:         s.Provider,
		WorkMode:         s.WorkMode,
		SpentUSD:         s.SpentUSD,
		PromptTokens:     s.PromptTokens,
		CompletionTokens: s.CompletionTokens,
		CacheReadTokens:  s.CacheReadTokens,
		CacheWriteTokens: s.CacheWriteTokens,
		Messages:         store.FromRuntimeMessages(s.Messages),
		Events:           s.Events,
		CreatedAt:        created,
	}
}

// saving lets the saves of this process finish one after the other. The chat
// saves in the background, and all its saves share one session lock.
var saving sync.Mutex

// Save writes the durable session atomically and persists its arc sidecar on a
// best-effort basis, matching the existing durability contract. The session
// record is authoritative; a sidecar failure must not turn a successful
// transcript save into a failed save.
func Save(s Snapshot) error {
	saving.Lock()
	defer saving.Unlock()
	if s.Lock == nil {
		lock, err := store.AcquireLock(s.ID)
		if err != nil {
			return err
		}
		defer lock.Release()
	} else if !s.Lock.Held() {
		return fmt.Errorf("session %s was not saved: it is closed here", s.ID)
	}
	next := s.Persistent()
	stored, err := store.Load(s.ID)
	changed := true
	if err == nil {
		if err := stored.CheckWorkspace(nil); err != nil {
			return err
		}
		// Update the durable record in place, preserving its writer revision,
		// creation time, title, workspace, and any detached-agent metadata.
		changed = stored.Model != next.Model || stored.Provider != next.Provider ||
			(next.WorkMode != "" && stored.WorkMode != next.WorkMode) || next.SpentUSD > stored.SpentUSD ||
			next.PromptTokens > stored.PromptTokens || next.CompletionTokens > stored.CompletionTokens ||
			next.CacheReadTokens > stored.CacheReadTokens || next.CacheWriteTokens > stored.CacheWriteTokens ||
			!reflect.DeepEqual(stored.Messages, next.Messages) || !reflect.DeepEqual(stored.Events, next.Events)
		stored.Model, stored.Provider = next.Model, next.Provider
		if next.WorkMode != "" {
			stored.WorkMode = next.WorkMode
		}
		stored.SpentUSD = max(stored.SpentUSD, next.SpentUSD)
		stored.PromptTokens = max(stored.PromptTokens, next.PromptTokens)
		stored.CompletionTokens = max(stored.CompletionTokens, next.CompletionTokens)
		stored.CacheReadTokens = max(stored.CacheReadTokens, next.CacheReadTokens)
		stored.CacheWriteTokens = max(stored.CacheWriteTokens, next.CacheWriteTokens)
		stored.Messages, stored.Events = next.Messages, next.Events
		next = stored
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if changed {
		if err := store.Save(next); err != nil {
			return err
		}
	}
	s.WAL.RemoveSaved(s.Mark)
	if s.Arc != nil && !s.Arc.IsEmpty() {
		_ = s.Arc.Save(filepath.Join(storage.SessionsDir(), s.ID))
	}
	return nil
}

// LoadArc loads the durable conversation arc for a session. A missing sidecar
// is returned as an error so callers can explicitly choose their new-arc
// fallback.
func LoadArc(id string) (*conversationarc.Arc, error) {
	return conversationarc.Load(filepath.Join(storage.SessionsDir(), id))
}

// NewArc creates the initial conversation arc for a session.
func NewArc() *conversationarc.Arc {
	return conversationarc.New()
}
