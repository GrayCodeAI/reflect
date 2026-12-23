package hooks

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Consent-change fixture for file hooks: first load baselines the hook's
// capability hash (directory already passed folder trust / user config);
// editing the hook command afterwards withholds the new version at load.
func TestLoadFileHooks_ConsentChangeWithholdsHook(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	hookPath := filepath.Join(dir, "hooks", "marker.md")
	if err := os.Mkdir(filepath.Dir(hookPath), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		ctx := WithAdditionalHooks(context.Background(), LoadFileHooks(""))
		if err := Execute(ctx, EventSessionStart, nil); err != nil {
			t.Fatal(err)
		}
	}
	write := func(marker string) {
		t.Helper()
		content := "---\nname: consent-marker\nevent: session_start\ncommand: touch " + marker + "\n---\n"
		if err := os.WriteFile(hookPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "approved"))
	run()
	if _, err := os.Stat(filepath.Join(dir, "approved")); err != nil {
		t.Fatalf("approved hook should run: %v", err)
	}

	// Capability change: new command. Second load must withhold it.
	write(filepath.Join(dir, "changed"))
	run()
	if _, err := os.Stat(filepath.Join(dir, "changed")); !os.IsNotExist(err) {
		t.Fatalf("changed hook must be withheld pending consent (stat err=%v)", err)
	}
}

func TestFileCapabilities(t *testing.T) {
	caps, ok := FileCapabilities([]byte("---\nname: x\nevent: pre_tool\ncommand: echo hi\npattern: \"*.go\"\n---\nbody\n"))
	if !ok || len(caps) != 1 {
		t.Fatalf("caps=%v ok=%v", caps, ok)
	}
	if _, ok := FileCapabilities([]byte("no frontmatter")); ok {
		t.Fatal("non-hook file must report ok=false")
	}
}
