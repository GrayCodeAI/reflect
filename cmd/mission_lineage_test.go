package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMissionArchiveCannotBeShadowedByProjectDirectory(t *testing.T) {
	state := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	t.Chdir(cwd)
	id := "abcdef12"
	write := func(dir, missionID, prompt string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data := "{\"id\":\"" + missionID + "\",\"prompt\":\"" + prompt + "\"}"
		if err := os.WriteFile(filepath.Join(dir, "mission.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(id, id, "shadow")
	archive := filepath.Join(state, "missions", id)
	write(archive, id, "original")
	for _, allowDir := range []bool{true, false} {
		m, err := readMission(id, allowDir)
		if err != nil || m.Prompt != "original" {
			t.Fatalf("wrong mission: %+v err=%v", m, err)
		}
	}
	write(archive, "22222222", "wrong id")
	if _, err := readMission(id, false); err == nil {
		t.Fatal("accepted mismatched mission")
	}
	if _, err := readMission(filepath.Join(cwd, id), false); err == nil {
		t.Fatal("diff accepted untrusted mission directory")
	}
	if m, err := readMission(filepath.Join(cwd, id), true); err != nil || m.Prompt != "shadow" {
		t.Fatalf("explicit recovery path: %v", err)
	}
}
