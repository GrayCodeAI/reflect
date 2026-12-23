package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/spf13/cobra"
)

func TestNativeHarnessInvocationScope(t *testing.T) {
	model := engine.HarnessPlugin{Name: "model.example", Model: func(b engine.ModelBinding) engine.ModelBinding { return b }}
	wantErr := errors.New("cli failed")
	err := withNativeHarness([]engine.HarnessPlugin{model}, func() error {
		if !nativeHarnessModel(model.Name) || len(nativeHarnessPlugins()) != 1 || len(nativeHarnessProviders()) != 1 {
			t.Fatal("native registrations unavailable during execution")
		}
		if err := withNativeHarness(nil, func() error { return nil }); err == nil {
			t.Fatal("concurrent execution accepted")
		}
		return wantErr
	})
	if !errors.Is(err, wantErr) || nativeHarnessModel(model.Name) || len(nativeHarnessPlugins()) != 0 || len(nativeHarnessProviders()) != 0 {
		t.Fatalf("invocation did not unwind: %v", err)
	}
	for _, invalid := range [][]engine.HarnessPlugin{
		{model, model},
		{{Name: "model.relay", Model: model.Model}},
		{{Name: "model.command", Model: model.Model}},
		{{Name: "missing"}},
	} {
		if err := withNativeHarness(invalid, func() error { t.Fatal("invalid plugin reached CLI"); return nil }); err == nil {
			t.Fatal("invalid plugin registered")
		}
	}
}

func TestNativePromptBuildsOnlyWhenSelected(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	calls := 0
	fail := false
	wantErr := errors.New("prompt failed")
	prompt := engine.HarnessPlugin{Name: "prompt.workspace", Prompt: func(_ context.Context, input engine.PromptContext) (string, error) {
		calls++
		if input.Workspace != cwd || input.Evaluation {
			t.Fatalf("wrong session prompt context: %+v", input)
		}
		if fail {
			return "", wantErr
		}
		return "generated", nil
	}}
	err := withNativeHarness([]engine.HarnessPlugin{prompt}, func() error {
		slots := append(engine.HarnessSlots(), profile.Slot{ID: "prompt", Kind: "prompt", Plugin: "prompt.reflect"})
		plan, err := profile.Resolve(slots, nativeHarnessProviders(), []profile.Layer{{Plugins: []profile.Binding{{ID: "prompt", Plugin: prompt.Name}}}})
		if err != nil {
			return err
		}
		oldPlan := mountedHarness.Swap(&plan)
		defer mountedHarness.Store(oldPlan)
		tree := &cobra.Command{}
		output := new(bytes.Buffer)
		tree.SetOut(output)
		if err := printHarnessPlan(tree); err != nil || !strings.Contains(output.String(), prompt.Name) || calls != 0 {
			t.Fatalf("inspecting prompt plugin: calls=%d output=%s err=%v", calls, output, err)
		}
		oldText, oldFile, oldAppend := systemPromptFlag, systemPromptFile, appendSystemPromptFlag
		defer func() { systemPromptFlag, systemPromptFile, appendSystemPromptFlag = oldText, oldFile, oldAppend }()
		systemPromptFlag, systemPromptFile, appendSystemPromptFlag = "", "", "extra"
		text, err := buildStartupSystemPrompt()
		if err != nil || text != "generated\n\nextra" || calls != 1 {
			t.Fatalf("build: text=%q err=%v calls=%d", text, err, calls)
		}
		session := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", text, nil, false)
		if err := applySessionHarness(session, plan); err != nil || calls != 1 || buildDeferredWorkspacePromptContext() != "" {
			t.Fatalf("mount reran or expanded prompt: calls=%d err=%v", calls, err)
		}
		fail = true
		if _, err := buildSystemPrompt(); !errors.Is(err, wantErr) || calls != 2 {
			t.Fatalf("build error lost: %v, calls=%d", err, calls)
		}
		systemPromptFlag = "inline"
		if text, err := buildSystemPrompt(); err != nil || text != "inline\n\nextra" || calls != 2 {
			t.Fatalf("inline override: %q err=%v calls=%d", text, err, calls)
		}
		systemPromptFlag, systemPromptFile = "", filepath.Join(cwd, "prompt.txt")
		if err := os.WriteFile(systemPromptFile, []byte("from file"), 0o600); err != nil {
			return err
		}
		if text, err := buildSystemPrompt(); err != nil || text != "from file\n\nextra" || calls != 2 {
			t.Fatalf("file override: %q err=%v calls=%d", text, err, calls)
		}
		return nil
	})
	if err != nil || nativeHarnessPrompt(prompt.Name) != nil {
		t.Fatalf("native prompt registration did not unwind: %v", err)
	}
	for _, name := range []string{"prompt.text", "prompt.reflect", "model.command"} {
		prompt.Name = name
		if err := withNativeHarness([]engine.HarnessPlugin{prompt}, func() error { return nil }); err == nil {
			t.Fatalf("accepted reserved name %q", name)
		}
	}
}

func TestOfflineStartupAndDaemonReady(t *testing.T) {
	p, err := profile.Resolve(engine.HarnessSlots(), engine.HarnessAlternatives(), []profile.Layer{
		{Plugins: []profile.Binding{{ID: "model", Plugin: "model.offline"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	old := mountedHarness.Swap(&p)
	t.Cleanup(func() { mountedHarness.Store(old) })
	factory := func(daemon.ChatRequest) (*engine.Session, error) {
		t.Fatal("probe ran inference setup")
		return nil, nil
	}
	if ok, reason := daemonReadyProbe(factory)(); !ok {
		t.Fatal(reason)
	}
	selection := startupSelection(reflectconfig.Settings{Provider: "ignored", Model: "ignored"})
	if selection.Provider != "offline" || selection.Model != "diagnostic" || loadWelcomeStatusSnapshot(reflectconfig.Settings{}, nil).setup.NeedsSetup {
		t.Fatal("offline startup consulted Relay model selection or credentials")
	}
	s := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "", nil, false)
	chat := chatModel{session: s}
	if text := chat.chatConnectionStatus(); !strings.Contains(text, "offline") || !strings.Contains(text, "diagnostic") {
		t.Fatalf("missing model identity in footer: %q", text)
	}
}

func TestServiceInvocationUnwindsOnCommandErrorAndRestoresSelection(t *testing.T) {
	// Run both launches in the same isolated process. The production entrypoint
	// configures process-wide Cobra output and should not modify other tests.
	const child = "REFLECT_TEST_SERVICE_REPEATED_INVOCATION"
	if os.Getenv(child) != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestServiceInvocationUnwindsOnCommandErrorAndRestoresSelection$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("repeated invocation: %v\n%s", err, out)
		}
		return
	}
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "offline")
	patch := filepath.Join(t.TempDir(), "service.json")
	if err := os.WriteFile(patch, []byte(`{"plugins":[{"id":"probe.resource","plugin":"service.probe"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	commandFailure, closeFailure := errors.New("command failed"), errors.New("close failed")
	var mounted, closed, calls int
	impl := engine.HarnessPlugin{Name: "service.probe", Service: func(_ context.Context, scope *services.Scope) (any, error) {
		mounted++
		return "data", scope.OnClose(func() error { closed++; return closeFailure })
	}}
	probe := &cobra.Command{Use: "service-invocation-test", RunE: func(*cobra.Command, []string) error {
		calls++
		if calls == 1 {
			return commandFailure
		}
		return nil
	}}
	rootCmd.AddCommand(probe)
	t.Cleanup(func() { rootCmd.RemoveCommand(probe); rootCmd.SetArgs(nil) })
	rootCmd.SetArgs([]string{"--patch", patch, probe.Name()})
	err := ExecuteWithHarnessPlugins(impl)
	if !errors.Is(err, commandFailure) || !errors.Is(err, closeFailure) {
		t.Fatalf("lost command or cleanup error: %v", err)
	}
	if nativeRegistry.Load() != nil || mounted != 1 || closed != 1 {
		t.Fatalf("first invocation: mounted %d closed %d", mounted, closed)
	}
	rootCmd.SetArgs([]string{probe.Name()})
	if err := ExecuteWithHarnessPlugins(impl); err != nil {
		t.Fatalf("bare invocation reused service: %v", err)
	}
	if calls != 2 || mounted != 1 || closed != 1 {
		t.Fatalf("unexpected lifetime: calls %d starts %d closes %d", calls, mounted, closed)
	}
}

func TestPresetDispatchesNativeApplication(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, "harness", "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"presets":{"sample":{"plugins":[{"id":"application","plugin":"app.sample","config":{"tag":"from preset"}}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "harness", "profiles", "test-app.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	rootCmd.SetOut(&output)
	rootCmd.SetArgs([]string{"--profile", "test-app", "--preset", "sample", "hello"})
	t.Cleanup(func() { rootCmd.SetOut(os.Stdout); rootCmd.SetArgs(nil) })
	app := engine.HarnessPlugin{Name: "app.sample", ValidateConfig: func(raw json.RawMessage) error { var fields struct{ Tag string }; return profile.Decode(raw, &fields) }, Application: func(_ context.Context, in engine.ApplicationContext) error {
		_, err := fmt.Fprintf(&output, "%s %s", strings.Join(in.Args, " "), in.Config)
		return err
	}}
	if err := ExecuteWithHarnessPlugins(app); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != `hello {"tag":"from preset"}` {
		t.Fatalf("output = %q", got)
	}
	if len(harnessPresets) != 0 || harnessProfile == "test-app" {
		t.Fatal("previous selection escaped invocation")
	}
}

func TestNativeCommandUsesProfileAndUnregisters(t *testing.T) {
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	path := filepath.Join(t.TempDir(), "override.json")
	if err := os.WriteFile(path, []byte(`{"plugins":[{"id":"command.hello","plugin":"hello.second"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var ran string
	makePlugin := func(name string) engine.HarnessPlugin {
		return engine.HarnessPlugin{Name: name, Command: &engine.CommandPlugin{Name: "hello", Description: "Greet the caller", Run: func(_ context.Context, in engine.ApplicationContext) error {
			ran = name + ":" + strings.Join(in.Args, " ")
			return nil
		}}}
	}
	rootCmd.SetArgs([]string{"--patch", path, "hello", "a", "b"})
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	if err := ExecuteWithHarnessPlugins(makePlugin("hello.first"), makePlugin("hello.second")); err != nil {
		t.Fatal(err)
	}
	if ran != "hello.second:a b" {
		t.Fatal(ran)
	}
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "hello" {
			t.Fatal("command survived host shutdown")
		}
	}
}
