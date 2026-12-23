package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func collectGarbage(t *testing.T, dryRun, asJSON bool) string {
	t.Helper()
	oldAge, oldDry, oldJSON := gcOlderThan, gcDryRun, gcJSON
	defer func() { gcOlderThan, gcDryRun, gcJSON = oldAge, oldDry, oldJSON }()
	gcOlderThan, gcDryRun, gcJSON = "30d", dryRun, asJSON
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := runGC(cmd, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestGCKeepsSessionsUsable(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	saved := &session.Session{ID: "old", Name: "rate limiter", CWD: "/work", Messages: []session.Message{
		{Role: "user", Content: "add a limiter"}, {Role: "assistant", Content: "Added."},
	}}
	if err := session.Save(saved); err != nil {
		t.Fatal(err)
	}
	lastUse := time.Now().Add(-60 * 24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(storage.SessionsDir(), "old.jsonl"), lastUse, lastUse); err != nil {
		t.Fatal(err)
	}
	running, err := session.AcquireLock("running")
	if err != nil {
		t.Fatal(err)
	}
	defer running.Release()
	if err := os.Chtimes(filepath.Join(storage.SessionsDir(), "running.lock"), lastUse, lastUse); err != nil {
		t.Fatal(err)
	}
	saving := filepath.Join(storage.SessionsDir(), ".reflect-session-1.tmp")
	if err := os.WriteFile(saving, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	var plan gcResult
	if out := collectGarbage(t, true, true); json.Unmarshal([]byte(out), &plan) != nil || plan.Compressed != 1 || plan.Artifacts != 0 {
		t.Errorf("dry run is not a JSON report of what gc will do:\n%s", out)
	}
	t.Log(collectGarbage(t, false, false))

	if _, err := os.Stat(filepath.Join(storage.SessionsDir(), "old.jsonl")); !os.IsNotExist(err) {
		t.Errorf("the old session was not compressed: %v", err)
	}
	got, err := session.Load("old")
	if err != nil {
		t.Errorf("the compressed session cannot be opened: %v", err)
	} else if len(got.Messages) != 2 || got.Messages[1].Content != "Added." || got.Name != "rate limiter" {
		t.Errorf("the compressed session changed: %+v", got)
	}
	list, err := session.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Label() != "rate limiter" || list[0].Preview != "add a limiter" || !list[0].UpdatedAt.Equal(lastUse) {
		t.Errorf("sessions list = %+v, want the old session from %v", list, lastUse)
	}

	var locked *session.SessionLockedError
	if second, err := session.AcquireLock("running"); !errors.As(err, &locked) {
		second.Release()
		t.Errorf("a second process can open the running session (err = %v)", err)
	}
	if _, err := os.Stat(saving); err != nil {
		t.Errorf("gc removed the file another process is saving to: %v", err)
	}
}
