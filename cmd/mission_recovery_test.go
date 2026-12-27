package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
)

func TestMissionIndexIsScopedNewestFirstAndOmitsPrivateFields(t *testing.T) {
	state := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	for i := 0; i < 3; i++ {
		repo := cwd
		if i == 2 {
			repo = t.TempDir()
		}
		m := mission.New("private prompt", mission.Config{RepoDir: repo})
		m.Features = []mission.Feature{{ID: "f", Description: "private description", Attempts: []mission.Attempt{{RepoPath: "draft", Verification: "private diagnostic"}}}}
		m.StartedAt = time.Unix(int64(i+1), 0)
		if err := m.BeginJournal(); err != nil {
			t.Fatal(err)
		}
		m.Status = mission.StatusFailed
		if err := m.Cleanup(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(state, "missions", "12345678"), 0o700); err != nil {
		t.Fatal(err)
	}
	rows, err := missionIndex(cwd)
	if err != nil || len(rows) != 2 || rows[0].Started.Unix() != 2 || len(rows[1].Worktrees) != 1 {
		t.Fatalf("index %v err=%v", rows, err)
	}
	data, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatalf("index includes private fields: %s", data)
	}
}

func TestMissionRecheckHistoryPreservesUnknownOutcome(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	id := "fedcba12"
	dir := recheckDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := missionRecheck{Started: time.Now().UTC(), Commit: "pinned", Status: "unknown"}
	if err := r.save(filepath.Join(dir, "1.json")); err != nil {
		t.Fatal(err)
	}
	r.Status = "passed"
	if err := r.save(filepath.Join(dir, "2.json")); err != nil {
		t.Fatal(err)
	}
	got, err := recheckHistory(id)
	if err != nil || !strings.Contains(got, "unknown") || !strings.Contains(got, "passed") || strings.Count(got, "pinned") != 2 {
		t.Fatalf("history %q err=%v", got, err)
	}
}
