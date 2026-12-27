package mission

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestMissionJournalDoesNotOverwriteOrMisreport(t *testing.T) {
	state := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	m := New("journal fixture", Config{})
	m.Features = testFeatures()
	if err := m.BeginJournal(); err != nil {
		t.Fatal(err)
	}
	defer m.Cleanup()
	dir := filepath.Join(state, "missions", m.ID)
	another := New("collision", Config{})
	another.ID = m.ID
	if err := another.BeginJournal(); err == nil {
		t.Fatal("overwrote existing mission")
	}
	m.Status = StatusRunning
	var workers sync.WaitGroup
	for _, f := range m.Features {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := m.trackCheckout(f.ID, "branch/"+f.ID, "main", "dir/"+f.ID); err != nil {
				t.Error(err)
			}
		}()
	}
	workers.Wait()
	live, err := LoadMission(dir)
	if err != nil || !live.Open || live.Status != StatusRunning || len(live.Active) != 2 {
		t.Fatalf("live=%+v err=%v", live, err)
	}
	if err := m.journal.writer.Close(); err != nil {
		t.Fatal(err)
	}
	// A process that lost its lock cannot publish a final result.
	m.journal = nil
	defer os.RemoveAll(m.Dir)
	m.Dir = ""
	lost, err := LoadMission(dir)
	if err != nil || lost.Open || lost.Status != StatusInterrupted || len(lost.Active) != 2 {
		t.Fatalf("lost=%+v err=%v", lost, err)
	}
	if err := another.BeginJournal(); err == nil {
		t.Fatal("overwrote interrupted mission")
	}
}

func TestMissionJournalClosesAfterVerification(t *testing.T) {
	state := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	m := New("journal fixture", Config{EnableVerifyPhase: true})
	m.Features = testFeatures()
	if err := m.BeginJournal(); err != nil {
		t.Fatal(err)
	}
	defer m.Cleanup()
	dir := filepath.Join(state, "missions", m.ID)
	worker := func(_ context.Context, f *Feature, _ string, cfg Config) (*Handoff, error) {
		err := cfg.trackCheckout(f.ID, f.Branch, cfg.BaseBranch, "working/"+f.ID)
		return &Handoff{CommitID: "result"}, err
	}
	verify := func(_ context.Context, f *Feature, _ *Handoff) (bool, string, error) {
		live, err := LoadMission(dir)
		if err != nil || live.Status != StatusVerifying || live.Checking != f.ID || !live.CompletedAt.IsZero() {
			t.Fatalf("premature verdict: %+v err=%v", live, err)
		}
		return true, "passed", nil
	}
	if err := m.RunStaged(context.Background(), worker, WithVerify(verify)); err != nil {
		t.Fatal(err)
	}
	if err := m.Cleanup(); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadMission(dir)
	if err != nil || saved.Open || len(saved.Active) != 0 || saved.Checking != "" || saved.Status != StatusCompleted {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
}

func TestMissionJournalFailsBeforeEditingWhenStorageBreaks(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	m := New("failure", Config{})
	if err := m.BeginJournal(); err != nil {
		t.Fatal(err)
	}
	defer m.Cleanup()
	path := filepath.Join(m.journal.dir, "mission.json")
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Config.trackCheckout("f", "branch", "main", "checkout"); err == nil {
		t.Fatal("proceeded without recovery location")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
