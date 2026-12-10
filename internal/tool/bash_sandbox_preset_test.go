package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestBashBogusSandboxEnvFailClosed(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "bogus-backend")
	t.Setenv("REFLECT_SANDBOX_PRESET", "")
	dir := t.TempDir()
	ctx := WithToolContext(t.Context(), &ToolContext{WorkingDir: dir})
	_, err := (BashTool{}).Execute(ctx, json.RawMessage(`{"command":"touch marker.txt"}`))
	if !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("err=%v, want SANDBOX_UNAVAILABLE", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "marker.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("command ran on host despite unenforceable sandbox: %v", statErr)
	}
}

func TestBashBogusSandboxPresetEnvFailClosed(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "docker")
	t.Setenv("REFLECT_SANDBOX_PRESET", "bogus-preset")
	ctx := WithToolContext(t.Context(), &ToolContext{WorkingDir: t.TempDir()})
	_, err := (BashTool{}).Execute(ctx, json.RawMessage(`{"command":"touch marker.txt"}`))
	if !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("err=%v, want SANDBOX_UNAVAILABLE", err)
	}
}

func TestResolveBashSandboxConfigPrecedence(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "")
	t.Setenv("REFLECT_SANDBOX_PRESET", "")
	t.Setenv("REFLECT_SANDBOX_IMAGE", "")

	// Preset-only env selects the os backend with that preset.
	t.Setenv("REFLECT_SANDBOX_PRESET", "workspace-write")
	cfg, err := resolveBashSandboxConfig(sandbox.Config{})
	if err != nil || cfg.Mode != sandbox.ModeOS || cfg.Preset != sandbox.PresetWorkspaceWrite {
		t.Fatalf("preset env: %+v %v", cfg, err)
	}
	t.Setenv("REFLECT_SANDBOX_PRESET", "")

	// Profile config is the fallback when env/settings enable nothing.
	cfg, err = resolveBashSandboxConfig(sandbox.Config{Mode: sandbox.ModeDocker, Preset: sandbox.PresetReadOnly})
	if err != nil || cfg.Mode != sandbox.ModeDocker || cfg.Preset != sandbox.PresetReadOnly {
		t.Fatalf("profile fallback: %+v %v", cfg, err)
	}

	// Bogus profile config fails closed instead of running on the host.
	if _, err := resolveBashSandboxConfig(sandbox.Config{Mode: sandbox.Mode("bogus")}); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("bogus profile: %v, want SANDBOX_UNAVAILABLE", err)
	}

	// Env mode beats profile (historical precedence).
	t.Setenv("REFLECT_SANDBOX", "bwrap")
	cfg, err = resolveBashSandboxConfig(sandbox.Config{Mode: sandbox.ModeDocker})
	if err != nil || cfg.Mode != sandbox.ModeBwrap {
		t.Fatalf("env precedence: %+v %v", cfg, err)
	}
}

func TestBashEscalationApproverRidesPermissionCheck(t *testing.T) {
	calls := 0
	tc := &ToolContext{PermissionCheck: func(_ context.Context, name string, args map[string]interface{}) (bool, string) {
		calls++
		if name != "Bash" {
			t.Fatalf("permission check tool=%q", name)
		}
		if args["sandbox_escalation_to"] != "workspace-write" {
			t.Fatalf("permission check args=%v", args)
		}
		return true, ""
	}}
	ctx := WithToolContext(t.Context(), tc)
	approve := bashEscalationApprover(ctx, "touch x")
	if approve == nil {
		t.Fatal("approver must be wired when PermissionCheck is set")
	}
	ok, err := approve(t.Context(), sandbox.Escalation{From: sandbox.PresetReadOnly, To: sandbox.PresetWorkspaceWrite, Backend: sandbox.ModeDocker, Reason: "permission denied"})
	if !ok || err != nil || calls != 1 {
		t.Fatalf("approve=%v,%v calls=%d", ok, err, calls)
	}

	// No permission check -> no approver -> no widening.
	if got := bashEscalationApprover(t.Context(), "touch x"); got != nil {
		t.Fatal("approver must be nil without a permission check")
	}
	denyCtx := WithToolContext(t.Context(), &ToolContext{
		PermissionCheck: func(context.Context, string, map[string]interface{}) (bool, string) {
			return false, "denied by policy"
		},
	})
	ok, err = bashEscalationApprover(denyCtx, "touch x")(t.Context(), sandbox.Escalation{From: sandbox.PresetReadOnly, To: sandbox.PresetWorkspaceWrite})
	if ok || err == nil {
		t.Fatalf("denied approve=%v,%v, want fail-closed denial", ok, err)
	}
}
