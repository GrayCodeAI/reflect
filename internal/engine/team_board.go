package engine

import "github.com/GrayCodeAI/reflect/internal/tool"

// SessionTasks gives children the root session's shared task board. Independent
// roots, including different clients of one daemon, have separate owners.
func (s *Session) SessionTasks() (*tool.TaskStore, error) {
	s.mu.Lock()
	if owner := s.taskOwner; owner != nil {
		s.mu.Unlock()
		return owner.SessionTasks()
	}
	defer s.mu.Unlock()
	if s.taskBoard != nil {
		return s.taskBoard, nil
	}
	store, err := tool.SessionTaskBoard(s.persist.Journal())
	if err == nil {
		s.taskBoard = store
	}
	return store, err
}
