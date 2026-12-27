// Package sandbox provides opt-in isolated execution for Reflect's tools.
//
// When enabled, shell commands run inside a container/OS sandbox with the
// working directory bind-mounted, so the agent can execute arbitrary commands
// without touching the host filesystem directly.
//
// Default mode is "off" (host execution), preserving existing behavior.
// Named presets (see presets.go) refine how the selected backend is
// constrained: read-only, workspace-write, or full (the backend default).
// A requested sandbox that cannot be enforced — unknown mode/preset,
// unsupported platform, or missing backend binary — fails closed with
// ErrSandboxUnavailable (code "SANDBOX_UNAVAILABLE"); callers must never
// silently fall back to host execution in that case.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// ErrSandboxUnavailable is the sentinel for "the requested sandbox cannot be
// enforced on this host". Its message is the stable code SANDBOX_UNAVAILABLE
// so tool results and logs can grep for it; wrap it with the specific reason.
var ErrSandboxUnavailable = errors.New("SANDBOX_UNAVAILABLE")

// Mode describes the sandbox backend.
type Mode string

const (
	ModeOff          Mode = "off"
	ModeDocker       Mode = "docker"
	ModeMicrosandbox Mode = "microsandbox"
	ModeBwrap        Mode = "bwrap"    // Linux: bubblewrap OS-level sandbox
	ModeSeatbelt     Mode = "seatbelt" // macOS: sandbox-exec profile
	ModeOS           Mode = "os"       // auto: bwrap on Linux, seatbelt on macOS
)

// Config holds sandbox settings. Mode selects the backend, Preset selects
// how tightly that backend is constrained (empty means full — the backend's
// historical default). A preset with no mode resolves to the OS backend.
type Config struct {
	Mode   Mode   `json:"mode,omitempty"`
	Preset Preset `json:"preset,omitempty"`
	Image  string `json:"image,omitempty"`
}

// DefaultImage is used when no image is configured.
const DefaultImage = "alpine:latest"

// lookPath is a seam for tests; production uses exec.LookPath.
var lookPath = exec.LookPath

// unavailable wraps ErrSandboxUnavailable with a specific reason.
func unavailable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSandboxUnavailable, fmt.Sprintf(format, args...))
}

// DockerAvailable reports whether the docker binary is on PATH and the daemon
// is reachable.
func DockerAvailable() bool {
	if _, err := lookPath("docker"); err != nil {
		return false
	}
	return exec.CommandContext(context.Background(), "docker", "info").Run() == nil
}

// MicrosandboxAvailable reports whether the msb CLI is on PATH.
func MicrosandboxAvailable() bool {
	_, err := lookPath("msb")
	return err == nil
}

// BwrapAvailable reports whether the bwrap binary is on PATH.
func BwrapAvailable() bool {
	_, err := lookPath("bwrap")
	return err == nil
}

// SeatbeltAvailable reports whether sandbox-exec is on PATH.
func SeatbeltAvailable() bool {
	_, err := lookPath("sandbox-exec")
	return err == nil
}

// concreteMode resolves the auto (os) mode for a given GOOS. Platforms with
// no OS-level backend (e.g. Windows) fail closed.
func concreteMode(mode Mode, goos string) (Mode, error) {
	if mode != ModeOS {
		return mode, nil
	}
	switch goos {
	case "darwin":
		return ModeSeatbelt, nil
	case "linux":
		return ModeBwrap, nil
	default:
		return "", unavailable("os sandbox backend is unsupported on %s (use docker or microsandbox)", goos)
	}
}

// checkAvailable verifies that cfg (already resolved, with a concrete mode)
// can be enforced on goos: platform support for OS backends and presence of
// the backend binary. Docker daemon reachability is checked separately in
// Run via DockerAvailable.
func checkAvailable(cfg Config, goos string, lookup func(string) (string, error)) error {
	mode := cfg.Mode
	if mode == ModeOS {
		concrete, err := concreteMode(mode, goos)
		if err != nil {
			return err
		}
		mode = concrete
	}
	switch mode {
	case ModeOff, "":
		return nil
	case ModeDocker:
		if _, err := lookup("docker"); err != nil {
			return unavailable("docker binary not found on PATH")
		}
	case ModeMicrosandbox:
		resolvedCfg, _ := ResolveConfig(cfg)
		if resolvedCfg.Preset != "" && resolvedCfg.Preset != PresetFull {
			return unavailable("microsandbox backend cannot enforce preset %q (its CLI exposes no read-only mount or network toggle); use docker, bwrap, or seatbelt", resolvedCfg.Preset)
		}
		if _, err := lookup("msb"); err != nil {
			return unavailable("msb (microsandbox) binary not found on PATH")
		}
	case ModeBwrap:
		if goos != "linux" {
			return unavailable("bwrap backend is unsupported on %s (Linux only)", goos)
		}
		if _, err := lookup("bwrap"); err != nil {
			return unavailable("bwrap binary not found on PATH")
		}
	case ModeSeatbelt:
		if goos != "darwin" {
			return unavailable("seatbelt backend is unsupported on %s (macOS only)", goos)
		}
		if _, err := lookup("sandbox-exec"); err != nil {
			return unavailable("sandbox-exec binary not found on PATH")
		}
	default:
		return unavailable("unknown sandbox mode %q", mode)
	}
	return nil
}

// ValidateAvailable reports whether cfg can be enforced on this host
// (platform + backend binary). It resolves presets and the os mode; it does
// not contact a docker daemon.
func ValidateAvailable(cfg Config) error {
	resolved, err := ResolveConfig(cfg)
	if err != nil {
		return err
	}
	return checkAvailable(resolved, runtime.GOOS, lookPath)
}

// Run executes command inside a sandbox with workdir bind-mounted.
// Returns combined stdout+stderr and an error. When mode is off it returns an
// error (callers that want host execution must not call Run); when a
// requested sandbox cannot be enforced it returns an ErrSandboxUnavailable
// error and the command is never executed unconfined.
func Run(ctx context.Context, cfg Config, workdir, command string) (string, error) {
	resolved, err := ResolveConfig(cfg)
	if err != nil {
		return "", err
	}
	if resolved.Mode == ModeOff || resolved.Mode == "" {
		// Caller should handle host execution; sandbox.Run is not a
		// passthrough. Explicit off is the only non-sandboxed state and
		// must be selected by the caller, never inferred from a bogus
		// requested backend (ResolveConfig already rejects those).
		return "", fmt.Errorf("sandbox: mode off")
	}
	concrete, err := concreteMode(resolved.Mode, runtime.GOOS)
	if err != nil {
		return "", err
	}
	resolved.Mode = concrete
	if err := checkAvailable(resolved, runtime.GOOS, lookPath); err != nil {
		return "", err
	}
	switch resolved.Mode {
	case ModeDocker:
		if !DockerAvailable() {
			return "", unavailable("docker binary or daemon unavailable")
		}
		args, err := dockerArgs(resolved, workdir, command)
		if err != nil {
			return "", err
		}
		out, err := procgroup.CombinedOutput(exec.CommandContext(ctx, "docker", args...)) // #nosec G204 -- args are controlled (image + bind mount + sh -c)
		return string(out), err
	case ModeMicrosandbox:
		args, err := microsandboxArgs(resolved, command)
		if err != nil {
			return "", err
		}
		out, err := procgroup.CombinedOutput(exec.CommandContext(ctx, "msb", args...)) // #nosec G204 -- args are controlled
		return string(out), err
	case ModeBwrap:
		args, err := bwrapArgs(resolved, workdir, command)
		if err != nil {
			return "", err
		}
		out, err := procgroup.CombinedOutput(exec.CommandContext(ctx, "bwrap", args...)) // #nosec G204
		return string(out), err
	case ModeSeatbelt:
		profile, err := seatbeltProfile(resolved, workdir)
		if err != nil {
			return "", err
		}
		args := []string{"-p", profile, "sh", "-c", command}
		cmd := exec.CommandContext(ctx, "sandbox-exec", args...) // #nosec G204 -- fixed system utility
		cmd.Dir = workdir
		out, err := procgroup.CombinedOutput(cmd)
		return string(out), err
	}
	return "", unavailable("unknown sandbox mode %q", resolved.Mode)
}

// Enabled reports whether a raw Config selects a sandbox backend. Callers
// should ResolveConfig first (preset-only configs resolve to the os
// backend); a preset field alone does not make a raw Config enabled, and a
// contradictory off+preset config resolves to an error, not to enabled.
func Enabled(cfg Config) bool {
	if _, ok := parsePresetToken(string(cfg.Mode)); ok {
		return true // preset named in the mode slot, e.g. settings sandbox="read-only"
	}
	mode, ok := parseModeToken(string(cfg.Mode))
	if !ok {
		return false
	}
	switch mode {
	case ModeDocker, ModeMicrosandbox, ModeBwrap, ModeSeatbelt, ModeOS:
		return true
	}
	return false
}

// NormalizeMode coerces a raw string into a Mode.
//
// Deprecated: NormalizeMode is lossy — unknown values (including bogus
// backend names) map to ModeOff, which would silently select host execution.
// Production callers must use ParseMode, ParseSandboxSetting, or
// ResolveConfig, which fail closed with ErrSandboxUnavailable instead. It is
// retained only for legacy display call sites that have been audited.
func NormalizeMode(raw string) Mode {
	mode, ok := parseModeToken(strings.TrimSpace(raw))
	if !ok {
		return ModeOff // legacy lossy mapping; see deprecation note above
	}
	return mode
}
