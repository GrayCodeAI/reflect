package config

import (
	"errors"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

func TestSetGlobalSettingSandboxAndPreset(t *testing.T) {
	testutil.IsolateStorage(t)

	if err := SetGlobalSetting("sandbox", "docker"); err != nil {
		t.Fatal(err)
	}
	if err := SetGlobalSetting("sandbox_preset", "workspace-write"); err != nil {
		t.Fatal(err)
	}
	s := LoadGlobalSettings()
	if s.Sandbox != "docker" || s.SandboxPreset != "workspace-write" {
		t.Fatalf("sandbox settings not persisted: %+v", s)
	}
	if got, ok := SettingValue(s, "sandbox"); !ok || got != "docker" {
		t.Fatalf("SettingValue(sandbox)=%q,%v", got, ok)
	}
	if got, ok := SettingValue(s, "sandboxpreset"); !ok || got != "workspace-write" {
		t.Fatalf("SettingValue(sandboxpreset)=%q,%v", got, ok)
	}

	// mode:preset syntax is accepted in the sandbox setting itself.
	if err := SetGlobalSetting("sandbox", "bwrap:read-only"); err != nil {
		t.Fatal(err)
	}

	// Bogus values are rejected at set time, never persisted.
	if err := SetGlobalSetting("sandbox", "bogus-backend"); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("bogus sandbox err=%v, want SANDBOX_UNAVAILABLE", err)
	}
	if err := SetGlobalSetting("sandbox_preset", "bogus"); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("bogus preset err=%v, want SANDBOX_UNAVAILABLE", err)
	}
	if got := LoadGlobalSettings().Sandbox; got != "bwrap:read-only" {
		t.Fatalf("bogus set must not overwrite stored sandbox, got %q", got)
	}
}

func TestMergeSettingsSandboxFieldsAndProjectSafety(t *testing.T) {
	base := Settings{Sandbox: "docker", SandboxPreset: "read-only"}
	merged := MergeSettings(base, Settings{Sandbox: "bwrap", SandboxPreset: "workspace-write"})
	if merged.Sandbox != "bwrap" || merged.SandboxPreset != "workspace-write" {
		t.Fatalf("merge: %+v", merged)
	}

	// A repo-local settings file must not change the sandbox posture.
	project := projectSafeSettings(Settings{Sandbox: "off", SandboxPreset: "full"})
	if project.Sandbox != "" || project.SandboxPreset != "" {
		t.Fatalf("project settings must strip sandbox fields: %+v", project)
	}
	preserved := MergeSettings(base, project)
	if preserved.Sandbox != "docker" || preserved.SandboxPreset != "read-only" {
		t.Fatalf("project overlay weakened user sandbox: %+v", preserved)
	}
}
