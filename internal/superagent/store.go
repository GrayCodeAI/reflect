package superagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
)

// Snapshot is the serializable state of a superagent Engine persisted across
// daemon restarts.
type Snapshot struct {
	Version     int                 `json:"version"`
	Policy      Policy              `json:"policy"`
	SeenTrigger map[string]bool     `json:"seen_trigger,omitempty"`
	Tickets     map[string]*Ticket  `json:"tickets,omitempty"`
	Threads     map[string][]string `json:"threads,omitempty"`
	NextTicket  int                 `json:"next_ticket"`
	NextAssign  int                 `json:"next_assign"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// Store persists superagent Engine state across daemon restarts.
type Store interface {
	Load() (*Snapshot, error)
	Save(Snapshot) error
}

// FileStore atomically persists Snapshot JSON on disk.
type FileStore struct {
	Path string
}

var _ Store = (*FileStore)(nil)

// NewFileStore creates a FileStore at path.
func NewFileStore(path string) *FileStore {
	return &FileStore{Path: path}
}

// Load reads Snapshot from disk; a missing file returns (nil, nil).
func (f *FileStore) Load() (*Snapshot, error) {
	if f == nil || strings.TrimSpace(f.Path) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(f.Path) // #nosec G304 -- store path is configured internally under reflect state dir
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read superagent state: %w", err)
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("parse superagent state: %w", err)
	}
	return &snap, nil
}

// Save writes Snapshot atomically to disk with 0600 permissions.
func (f *FileStore) Save(snap Snapshot) error {
	if f == nil || strings.TrimSpace(f.Path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o750); err != nil {
		return fmt.Errorf("create superagent state dir: %w", err)
	}
	snap.Version = 1
	snap.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("encode superagent state: %w", err)
	}
	return installtxn.WriteFileAtomically(f.Path, append(data, '\n'), 0o600)
}

// NewPersistentEngine constructs an Engine backed by store, hydrating any prior
// persisted tickets, policy, and deduplication state on startup.
func NewPersistentEngine(policy Policy, store Store) (*Engine, error) {
	eng := NewEngine(policy)
	eng.store = store
	if store == nil {
		return eng, nil
	}
	snap, err := store.Load()
	if err != nil {
		return nil, err
	}
	if snap != nil {
		if snap.Policy.Version > 0 {
			eng.policy = snap.Policy
		}
		if snap.SeenTrigger != nil {
			eng.seenTrigger = snap.SeenTrigger
		}
		if snap.Tickets != nil {
			eng.tickets = snap.Tickets
		}
		if snap.Threads != nil {
			eng.threads = snap.Threads
		}
		eng.nextTicket = snap.NextTicket
		eng.nextAssign = snap.NextAssign
	}
	return eng, nil
}

// ResolveTicket applies a human operator decision (`approve`, `reply`,
// `acknowledge`, or `dismiss`) to a ticket waiting in the attention queue and
// persists the updated state.
func (e *Engine) ResolveTicket(ticketID, action, note, actor string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	tk, ok := e.tickets[ticketID]
	if !ok {
		return fmt.Errorf("superagent: unknown ticket %q", ticketID)
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "reply"
	}
	now := time.Now().UTC()
	note = strings.TrimSpace(note)
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "operator"
	}
	switch act {
	case "approve", "reply", "acknowledge":
		summary := fmt.Sprintf("Operator %s (%s)", act, actor)
		if note != "" {
			summary += ": " + note
		}
		tk.LatestReport = &Report{
			Kind:      ReportProgress,
			Summary:   summary,
			Timestamp: now,
		}
		tk.FollowUps = append(tk.FollowUps, Trigger{
			TriggerID:  fmt.Sprintf("resolve-%s-%d", ticketID, now.UnixNano()),
			Source:     "operator",
			ThreadID:   tk.ThreadID,
			Actor:      actor,
			Text:       summary,
			ReceivedAt: now,
		})
		tk.Open = true
		tk.UpdatedAt = now
	case "dismiss":
		tk.LatestReport = &Report{
			Kind:      ReportDropped,
			Summary:   firstNonEmptyNote(note, "Dismissed by operator"),
			Timestamp: now,
		}
		tk.Open = false
		tk.StoppedByUser = true
		tk.StopReason = firstNonEmptyNote(note, "dismissed")
		tk.UpdatedAt = now
	default:
		return errors.New("superagent: action must be approve, reply, acknowledge, or dismiss")
	}
	e.persistLocked()
	return nil
}

func (e *Engine) persistLocked() {
	if e.store == nil {
		return
	}
	_ = e.store.Save(Snapshot{
		Version:     1,
		Policy:      e.policy,
		SeenTrigger: e.seenTrigger,
		Tickets:     e.tickets,
		Threads:     e.threads,
		NextTicket:  e.nextTicket,
		NextAssign:  e.nextAssign,
	})
}

func firstNonEmptyNote(note, fallback string) string {
	if strings.TrimSpace(note) != "" {
		return strings.TrimSpace(note)
	}
	return fallback
}
