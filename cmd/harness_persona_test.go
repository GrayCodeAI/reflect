package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestPerPersonaChildPresetUsesActualSpawn(t *testing.T) {
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "default")
	workspace := t.TempDir()
	if err := os.MkdirAll(storage.PersonasDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, preset := range map[string]string{"reader": "read", "writer": "write", "chat": "chat", "invalid": "invalid", "unknown": "absent"} {
		data := fmt.Sprintf("---\nname: %s\npreset: %s\n---\nPersona %s", name, preset, name)
		if err := os.WriteFile(filepath.Join(storage.PersonasDir(), name+".md"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	patchDir := filepath.Join(storage.ConfigDir(), "harness")
	if err := os.MkdirAll(patchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	patch := `{
	  "plugins":[{"id":"loop","plugin":"test.persona-loop"},{"id":"shared.prompt","plugin":"test.persona-text"}],
	  "presets":{
	    "base":{"plugins":[{"id":"tool.Write","enabled":false}]},
	    "read":{"use":["base"],"plugins":[{"id":"prompt","plugin":"prompt.service","config":{"service":"shared.prompt"}}]},
	    "write":{"plugins":[{"id":"model","plugin":"test.persona-model"},{"id":"loop","plugin":"test.writer-loop"},{"id":"tool.Read","enabled":false},{"id":"prompt","plugin":"prompt.text","config":{"text":"Writer instructions"}}]},
	    "chat":{"plugins":[{"id":"model","plugin":"model.offline"},{"id":"loop","plugin":"loop.chat"}]},
	    "invalid":{"plugins":[{"id":"model","plugin":"missing.transport"}]}
	  }}`
	if err := os.WriteFile(filepath.Join(patchDir, "patch.json"), []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	type observation struct {
		model  string
		prompt string
		tools  []string
		turns  int
	}
	observed := make(chan observation, 4)
	entered := make(chan struct{})
	release := make(chan struct{})
	loop := engine.HarnessPlugin{Name: "test.persona-loop", Loop: func(ctx context.Context, s *engine.Session, out chan<- engine.StreamEvent) {
		prompt := s.Persistence().System()
		obs := observation{model: s.Model(), prompt: prompt, turns: s.LifecycleSvc().Limits().MaxTurns()}
		for _, tool := range s.Tools().Registry().PrimaryTools() {
			obs.tools = append(obs.tools, tool.Name())
		}
		observed <- obs
		if strings.Contains(prompt, "Persona reader") {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
		}
		out <- engine.StreamEvent{Type: "content", Content: prompt}
	}}
	text := engine.HarnessPlugin{Name: "test.persona-text", Service: func(context.Context, *services.Scope) (any, error) { return "Reader instructions", nil }}
	writerLoop := engine.HarnessPlugin{Name: "test.writer-loop", Loop: func(ctx context.Context, s *engine.Session, out chan<- engine.StreamEvent) {
		if !strings.Contains(s.Persistence().System(), "Writer instructions") {
			out <- engine.StreamEvent{Type: "error", Content: "writer loop was bound to the wrong persona"}
			return
		}
		loop.Loop(ctx, s, out)
	}}
	model := engine.HarnessPlugin{Name: "test.persona-model", Model: func(b engine.ModelBinding) engine.ModelBinding {
		b.Model = "child-model"
		return b
	}}
	err := withNativeHarness([]engine.HarnessPlugin{loop, text, model, writerLoop}, func() error {
		boot, err := composeHarness(installedHarnessBundle, false)
		if err != nil {
			return err
		}
		if err := mountCommandHarness(execCmd, boot.plan, boot.services); err != nil {
			return err
		}
		parent := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "Parent", tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{}), false)
		parent.SetWorkingDir(workspace)
		if err := applySessionHarness(parent, boot.plan); err != nil {
			return err
		}
		parent.WireAgentTool()
		if err := parent.SetMaxTurns(3); err != nil {
			return err
		}
		// Spawn through the actual tool adapter; keep the first realm alive while
		// another persona runs in the same parent.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		spawn := func(name string) {
			wg.Go(func() {
				params, _ := json.Marshal(map[string]string{"prompt": "run", "persona": name, "subagent_type": "general"})
				tc := tool.WithToolContext(ctx, &tool.ToolContext{AgentSpawnFn: parent.Tools().AgentSpawnFn()})
				_, err := (tool.AgentTool{}).Execute(tc, params)
				errs <- err
			})
		}
		spawn("reader")
		select {
		case <-entered:
		case err := <-errs:
			return fmt.Errorf("reader never started: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		}
		if len(invocationServices().RealmNames()) != 1 {
			return errors.New("reader has no private prompt realm")
		}
		spawn("writer")
		if err := <-errs; err != nil {
			return err
		}
		close(release)
		wg.Wait()
		if err := <-errs; err != nil {
			return err
		}
		one, two := <-observed, <-observed
		if !strings.Contains(one.prompt, "Reader instructions") || !slices.Equal(one.tools, []string{"Read"}) ||
			!strings.Contains(two.prompt, "Writer instructions") || !slices.Equal(two.tools, []string{"Write"}) || one.model != "diagnostic" || two.model != "child-model" || one.turns != 3 || two.turns != 3 {
			t.Fatalf("incorrect child composition: %+v %+v", one, two)
		}
		chat, err := parent.SpawnController().Spawn(ctx, agentcontracts.SpawnRequest{Prompt: "offline", Persona: "chat"})
		if err != nil || !strings.Contains(chat.Output, "Reflect offline diagnostic") || parent.Model() != "diagnostic" {
			return fmt.Errorf("independent model and chat loop: %v: %s", err, chat.Output)
		}
		if len(invocationServices().RealmNames()) != 0 || len(parent.Tools().Registry().PrimaryTools()) != 2 ||
			parent.LifecycleSvc().Limits().MaxTurns() != 3 {
			return errors.New("parent mutated or child realm leaked")
		}
		if _, err := parent.SpawnController().Spawn(ctx, agentcontracts.SpawnRequest{Prompt: "test", Persona: "reader", CWD: t.TempDir()}); err == nil || len(invocationServices().RealmNames()) != 0 {
			return fmt.Errorf("escaped parent workspace or leaked a prompt realm after rejected spawn: %v", err)
		}
		for _, name := range []string{"invalid", "unknown", "missing"} {
			if _, err := parent.SpawnController().Spawn(ctx, agentcontracts.SpawnRequest{Prompt: "test", Persona: name}); err == nil {
				return fmt.Errorf("accepted invalid persona %q", name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
