package tool

import (
	"context"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

func TestResolveBashSandboxConfigCtxChildOverride(t *testing.T) {
	t.Setenv("REFLECT_SANDBOX", "")
	t.Setenv("REFLECT_SANDBOX_PRESET", "")

	childCfg := sandbox.Config{
		Mode:   sandbox.ModeOS,
		Preset: sandbox.PresetWorkspaceWrite,
	}
	ctx := WithToolContext(context.Background(), &ToolContext{
		Sandbox: &childCfg,
	})
	got, err := resolveBashSandboxConfigCtx(ctx, sandbox.Config{})
	if err != nil {
		t.Fatalf("resolveBashSandboxConfigCtx: %v", err)
	}
	if got.Mode != sandbox.ModeOS || got.Preset != sandbox.PresetWorkspaceWrite {
		t.Fatalf("expected child ModeOS/workspace-write, got %+v", got)
	}

	// Host env/settings sandbox takes precedence over child fallback.
	t.Setenv("REFLECT_SANDBOX", "docker")
	gotHost, err := resolveBashSandboxConfigCtx(ctx, sandbox.Config{})
	if err != nil {
		t.Fatalf("resolveBashSandboxConfigCtx with env: %v", err)
	}
	if gotHost.Mode != sandbox.ModeDocker {
		t.Fatalf("expected host env docker precedence, got %+v", gotHost)
	}
}
