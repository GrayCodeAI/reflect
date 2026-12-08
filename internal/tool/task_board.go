package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// Board revisions preserve mutation order when concurrently finishing agents
// append to their parent's journal after releasing the store lock.
type boardChange struct {
	Revision uint64   `json:"revision"`
	Next     int      `json:"next"`
	Task     *Task    `json:"task,omitempty"`
	Removed  []string `json:"removed,omitempty"`
	Reset    bool     `json:"reset,omitempty"`
}

// SessionTaskBoard reconstructs a shared task list from one session's journal.
// Passing nil creates a private, in-memory board.
func SessionTaskBoard(log *eventlog.Log) (*TaskStore, error) {
	s := &TaskStore{tasks: make(map[string]*Task), boardJournal: log}
	if log != nil {
		if err := s.replayBoard(log.OfType(eventlog.TeamTaskChanged)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// ProjectTeamTasks reads a session projection without attaching a publisher.
func ProjectTeamTasks(events []eventlog.Event) ([]*Task, error) {
	s := &TaskStore{tasks: make(map[string]*Task)}
	if err := s.replayBoard(events); err != nil {
		return nil, err
	}
	tasks := s.List()
	slices.SortFunc(tasks, func(a, b *Task) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return tasks, nil
}

func (s *TaskStore) replayBoard(events []eventlog.Event) error {
	var updates []boardChange
	for _, e := range events {
		if e.Type != eventlog.TeamTaskChanged {
			continue
		}
		change, ok := e.Data.(boardChange)
		if !ok {
			raw, ok := e.Data.(json.RawMessage)
			if !ok || json.Unmarshal(raw, &change) != nil {
				return errors.New("invalid session task record")
			}
		}
		updates = append(updates, change)
	}
	slices.SortFunc(updates, func(a, b boardChange) int {
		return cmp.Compare(a.Revision, b.Revision)
	})
	for _, ch := range updates {
		if ch.Revision == 0 || ch.Revision == s.boardRevision || ch.Next < 0 {
			return fmt.Errorf("invalid session task revision %d", ch.Revision)
		}
		if ch.Reset {
			clear(s.tasks)
		}
		for _, id := range ch.Removed {
			delete(s.tasks, id)
		}
		if ch.Task != nil {
			if ch.Task.ID == "" {
				return errors.New("session task has no ID")
			}
			s.tasks[ch.Task.ID] = cloneScheduledTask(ch.Task)
		}
		s.boardRevision, s.next = ch.Revision, ch.Next
	}
	return nil
}

// unlockChange captures only the modified task or deleted IDs while locked.
// Journal listeners run after the lock is released.
func (s *TaskStore) unlockChange(task *Task, removed []string, reset bool) {
	log := s.boardJournal
	if log == nil {
		s.mu.Unlock()
		return
	}
	s.boardRevision++
	change := boardChange{Revision: s.boardRevision, Next: s.next, Removed: slices.Clone(removed), Reset: reset}
	if task != nil {
		change.Task = cloneScheduledTask(task)
	}
	s.mu.Unlock()
	log.AppendIgnorable(eventlog.TeamTaskChanged, change)
}

func taskStoreFor(ctx context.Context) (*TaskStore, error) {
	if tc := GetToolContext(ctx); tc != nil && tc.Tasks != nil {
		return tc.Tasks()
	}
	return GetTaskStore(), nil
}
