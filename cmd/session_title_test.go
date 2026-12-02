package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/spf13/cobra"
)

func TestTitlingWithTransientJournalKeepsRecordedEvents(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", root)
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "offline")
	f := filepath.Join(root, "transient.json")
	if err := os.WriteFile(f, []byte(`{"plugins":[{"id":"journal","plugin":"journal.transient"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := harnessPatches
	harnessPatches = []string{f}
	t.Cleanup(func() { harnessPatches = prev })
	sess := engine.NewSession("test", "fixture", "system", nil)
	sess.AddUser("Keep the journal")
	stored := &session.Session{ID: "title-fixture", Messages: session.FromRuntimeMessages(sess.RawMessages()), Events: sess.JournalWire()}
	if err := session.Save(stored); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command := &cobra.Command{}
	command.SetContext(t.Context())
	command.SetOut(&output)
	previousPlan := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previousPlan) })
	if err := withNativeHarness(nil, func() error {
		if err := prepareHarness(sessionsCmd); err != nil {
			return err
		}
		if mountedHarness.Load().Choice("journal") != "journal.transient" {
			t.Fatal("test profile did not select transient journal")
		}
		return runSessionTitle(command, []string{stored.ID})
	}); err != nil {
		t.Fatal(err)
	}
	resumed, err := session.Load(stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	if output.String() != "Keep the journal\n" || resumed.Name != "Keep the journal" || len(resumed.Events) != len(stored.Events) || len(resumed.Events) == 0 {
		t.Fatalf("output %q, durable name %q, events %d/%d", output.String(), resumed.Name, len(resumed.Events), len(stored.Events))
	}
}
