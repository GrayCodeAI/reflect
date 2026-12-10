package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/automemory"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func setupMemoryHome(t *testing.T) *automemory.Store {
	t.Helper()
	state := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	t.Setenv("REFLECT_MEMORY_TOOL", "")
	store := automemory.NewStore("")
	if _, err := store.Add("deploy-notes", "Deploy Notes", "Staging needs VPN", "Run staging deploy only over VPN."); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	return store
}

func lastMessage(ml *chatModel) string {
	if len(ml.messages) == 0 {
		return ""
	}
	return ml.messages[len(ml.messages)-1].content
}

func TestMemorySubcommandListAndShow(t *testing.T) {
	setupMemoryHome(t)
	sub := &memorySubcommand{}

	ml := &chatModel{}
	if _, cmd := sub.Handle(ml, []string{"list"}, "/memory list"); cmd != nil {
		t.Fatal("list should not return a tea.Cmd")
	}
	if got := lastMessage(ml); !strings.Contains(got, "deploy-notes") || !strings.Contains(got, "Staging needs VPN") {
		t.Fatalf("list output = %q", got)
	}

	ml = &chatModel{}
	sub.Handle(ml, []string{"show", "deploy-notes"}, "/memory show deploy-notes")
	if got := lastMessage(ml); !strings.Contains(got, "Run staging deploy only over VPN.") {
		t.Fatalf("show output = %q", got)
	}

	ml = &chatModel{}
	sub.Handle(ml, []string{"show", "missing"}, "/memory show missing")
	if got := lastMessage(ml); !strings.Contains(got, "not found") {
		t.Fatalf("show missing = %q, want not-found message", got)
	}
}

func TestMemorySubcommandListShowsUnindexedOrphan(t *testing.T) {
	store := setupMemoryHome(t)
	// Hand-created topic file with no index line.
	orphanPath := store.TopicPath("hand-made")
	if err := os.MkdirAll(filepath.Dir(orphanPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanPath, []byte("# Hand Made\n\norphan body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := &memorySubcommand{}
	ml := &chatModel{}
	sub.Handle(ml, []string{"list"}, "/memory list")
	got := lastMessage(ml)
	if !strings.Contains(got, "deploy-notes") {
		t.Fatalf("list should still show indexed entries:\n%s", got)
	}
	if !strings.Contains(got, "hand-made") || !strings.Contains(got, "(unindexed)") {
		t.Fatalf("list should show the orphan marked unindexed:\n%s", got)
	}

	// Empty index + orphan only: the orphan still surfaces.
	emptyStore := automemory.NewStore(t.TempDir())
	p := emptyStore.TopicPath("lone-orphan")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# Lone\n\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = memoryListText(emptyStore, false)
	if !strings.Contains(got, "lone-orphan") || !strings.Contains(got, "(unindexed)") {
		t.Fatalf("empty-index list should show the orphan:\n%s", got)
	}
}

func TestMemorySubcommandEditReturnsExecCmd(t *testing.T) {
	store := setupMemoryHome(t)
	t.Setenv("EDITOR", "true") // harmless editor; ExecProcess is not run here
	sub := &memorySubcommand{}

	ml := &chatModel{}
	_, cmd := sub.Handle(ml, []string{"edit"}, "/memory edit")
	if cmd == nil {
		t.Fatal("/memory edit should return an ExecProcess Cmd")
	}
	if _, err := os.Stat(store.IndexPath()); err != nil {
		t.Fatalf("index should exist for editing: %v", err)
	}

	ml = &chatModel{}
	_, cmd = sub.Handle(ml, []string{"edit", "deploy-notes"}, "/memory edit deploy-notes")
	if cmd == nil {
		t.Fatal("/memory edit <slug> should return an ExecProcess Cmd")
	}
	if _, err := os.Stat(store.TopicPath("deploy-notes")); err != nil {
		t.Fatalf("topic should exist: %v", err)
	}

	ml = &chatModel{}
	if _, cmd := sub.Handle(ml, []string{"edit", "nope"}, "/memory edit nope"); cmd != nil {
		t.Fatal("edit of unknown slug must not launch an editor")
	}
	if got := lastMessage(ml); !strings.Contains(got, "not found") {
		t.Fatalf("edit unknown = %q", got)
	}
}

func TestMemorySubcommandNoArgsShowsIndexAndHint(t *testing.T) {
	setupMemoryHome(t)
	sub := &memorySubcommand{}
	ml := &chatModel{}
	sub.Handle(ml, nil, "/memory")
	got := strings.Join([]string{lastMessage(ml), ml.messages[0].content}, "\n")
	if !strings.Contains(got, "deploy-notes") {
		t.Fatalf("/memory output = %q, want index listing", got)
	}
	if !strings.Contains(got, "Memory tool is OFF") {
		t.Fatalf("/memory output should state default-off tool state:\n%s", got)
	}
}

// TestMemoryToolAbsentFromCatalogWhenDisabled proves the default-off
// gate: with no setting and no env, the Memory native tool plugin is
// unavailable (so enabled()/selectedNativeTools exclude it), and the
// env override enables it.
func TestMemoryToolAbsentFromCatalogWhenDisabled(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", configDir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_MEMORY_TOOL", "")
	t.Chdir(t.TempDir())

	var memoryPlugin *nativeToolPlugin
	for i := range nativeToolPlugins() {
		p := nativeToolPlugins()[i]
		if p.tool.Name() == "Memory" {
			memoryPlugin = &p
			break
		}
	}
	if memoryPlugin == nil {
		t.Fatal("Memory tool plugin not registered in nativeToolPlugins")
	}
	if memoryPlugin.available == nil || memoryPlugin.available() {
		t.Fatal("Memory tool must be unavailable (absent from catalog) by default")
	}

	t.Setenv("REFLECT_MEMORY_TOOL", "1")
	if !memoryPlugin.available() {
		t.Fatal("REFLECT_MEMORY_TOOL=1 should enable the Memory tool")
	}
	t.Setenv("REFLECT_MEMORY_TOOL", "0")
	if memoryPlugin.available() {
		t.Fatal("REFLECT_MEMORY_TOOL=0 should keep the Memory tool absent")
	}
	_ = filepath.Join // keep filepath import if assertions change
	_ = tool.MemoryTool{}
}

func TestMemoryToolEnabledViaSettingsFile(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte(`{"memory_tool":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_CONFIG_DIR", configDir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_MEMORY_TOOL", "")
	t.Chdir(t.TempDir())
	if !automemory.IsEnabled() {
		t.Fatal("memory_tool:true in settings.json should enable the tool")
	}
}
