package mission

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/gofrs/flock"
)

const writerLock = "writer.lock"

type missionJournal struct {
	dir    string
	writer *flock.Flock
}

// BeginJournal reserves an archive exclusively before workers can run.
// Transcripts stay in scratch space. Only mission state is mirrored live.
func (m *Mission) BeginJournal() error {
	if m.Dir != "" || m.journal != nil || !ValidMissionID(m.ID) {
		return fmt.Errorf("cannot start a new journal for mission %q", m.ID)
	}
	root := filepath.Join(storage.StateDir(), "missions")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	dir := filepath.Join(root, m.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("reserve mission archive: %w", err)
	}
	lock := flock.New(filepath.Join(dir, writerLock))
	ok, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("mission %s already has a writer", m.ID)
	}
	scratch, err := m.createDir()
	if err != nil {
		_ = lock.Close()
		return err
	}
	m.Dir = scratch
	m.journal = &missionJournal{dir: dir, writer: lock}
	m.Open = true
	m.Config.trackCheckout = m.trackCheckout
	return m.persistState()
}

// ValidMissionID accepts only generated archive names.
func ValidMissionID(id string) bool {
	if len(id) != 8 {
		return false
	}
	for _, ch := range id {
		if (ch < 'a' || ch > 'f') && (ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}

// Record the branch and location before any setup script or model tool
// runs. Do not start editing when the recovery record cannot be saved.
func (m *Mission) trackCheckout(id, branch, base, dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Active == nil {
		m.Active = make(map[string]Attempt)
	}
	m.Active[id] = Attempt{Branch: branch, Base: base, RepoPath: dir}
	return m.persistLocked()
}

// A held writer lock is evidence of a live host, irrespective of timestamps.
// A dead host cannot establish the outcome of a tool still in flight.
func LoadMission(dir string) (*Mission, error) {
	m, err := readSnapshot(dir)
	if err != nil || !m.Open {
		return m, err
	}
	probe := flock.New(filepath.Join(dir, writerLock), flock.SetFlag(os.O_RDONLY))
	defer func() { _ = probe.Close() }()
	free, err := probe.TryRLock()
	if err != nil {
		return nil, fmt.Errorf("check mission writer: %w", err)
	}
	if free {
		// Finalization could have completed between the read and lock.
		m, err = readSnapshot(dir)
		if err != nil || !m.Open {
			return m, err
		}
		m.Status = StatusInterrupted
		m.Open = false
		for i := range m.Reviews {
			if m.Reviews[i].Status == "pending" {
				m.Reviews[i].Status = "interrupted"
			}
		}
	} else if m.Status == StatusCompleted {
		m.Status = StatusRunning
	}
	m.CompletedAt = time.Time{}
	return m, nil
}
