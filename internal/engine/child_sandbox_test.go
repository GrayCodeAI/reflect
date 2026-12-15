package engine

import (
	"errors"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

func TestResolveChildSandboxConfig(t *testing.T) {
	// Empty request inherits parent config if present.
	parentCfg := &sandbox.Config{Mode: sandbox.ModeOS, Preset: sandbox.PresetWorkspaceWrite}
	got, err := ResolveChildSandboxConfig("", parentCfg)
	if err != nil {
		t.Fatalf("inherit failed: %v", err)
	}
	if got == nil || got.Mode != sandbox.ModeOS {
		t.Fatalf("expected inherited ModeOS, got %+v", got)
	}

	// Explicit "off" clears inherited config.
	gotOff, err := ResolveChildSandboxConfig("off", parentCfg)
	if err != nil || gotOff != nil {
		t.Fatalf("expected nil on off, got %+v err=%v", gotOff, err)
	}

	// "auto" either activates ModeOS (if bwrap/seatbelt exists) or degrades gracefully without error.
	gotAuto, err := ResolveChildSandboxConfig("auto", nil)
	if err != nil {
		t.Fatalf("auto should never fail: %v", err)
	}
	if sandbox.BwrapAvailable() || sandbox.SeatbeltAvailable() {
		if gotAuto == nil || gotAuto.Mode != sandbox.ModeOS || gotAuto.Preset != sandbox.PresetWorkspaceWrite {
			t.Fatalf("expected ModeOS + workspace-write on auto, got %+v", gotAuto)
		}
	} else if gotAuto != nil {
		t.Fatalf("expected nil fallback when host OS sandbox unavailable, got %+v", gotAuto)
	}

	// Bogus mode fails closed with ErrSandboxUnavailable.
	if _, err := ResolveChildSandboxConfig("bogus-mode", nil); !errors.Is(err, sandbox.ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable, got %v", err)
	}
}
