package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseSandboxSettingMatrix(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		preset     string
		wantMode   Mode
		wantPreset Preset
	}{
		{"empty is off/full", "", "", ModeOff, PresetFull},
		{"explicit off", "off", "", ModeOff, PresetFull},
		{"backend defaults full", "docker", "", ModeDocker, PresetFull},
		{"backend preset pair", "docker:read-only", "", ModeDocker, PresetReadOnly},
		{"preset backend pair reversed", "workspace-write:bwrap", "", ModeBwrap, PresetWorkspaceWrite},
		{"preset alone selects os", "read-only", "", ModeOS, PresetReadOnly},
		{"full alone selects os", "full", "", ModeOS, PresetFull},
		{"readonly alias", "readonly", "", ModeOS, PresetReadOnly},
		{"underscore preset", "docker:workspace_write", "", ModeDocker, PresetWorkspaceWrite},
		{"explicit preset field", "seatbelt", "workspace-write", ModeSeatbelt, PresetWorkspaceWrite},
		{"preset field alone selects os", "", "read-only", ModeOS, PresetReadOnly},
		{"os with preset", "os:workspace-write", "", ModeOS, PresetWorkspaceWrite},
		{"case and space tolerant", " Docker : Read-Only ", "", ModeDocker, PresetReadOnly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseSandboxSetting(tc.mode, tc.preset)
			if err != nil {
				t.Fatalf("ParseSandboxSetting(%q,%q): %v", tc.mode, tc.preset, err)
			}
			if cfg.Mode != tc.wantMode || cfg.Preset != tc.wantPreset {
				t.Fatalf("got {%q %q}, want {%q %q}", cfg.Mode, cfg.Preset, tc.wantMode, tc.wantPreset)
			}
		})
	}
}

func TestParseSandboxSettingFailClosed(t *testing.T) {
	cases := []struct{ name, mode, preset string }{
		{"bogus backend", "bogus-backend", ""},
		{"bogus preset in pair", "docker:bogus", ""},
		{"bogus preset field", "docker", "bogus"},
		{"off plus preset", "off", "read-only"},
		{"conflicting presets", "docker:read-only", "full"},
		{"empty pair side", "docker:", ""},
		{"double pair", "docker:read-only:extra", ""},
		{"two modes", "docker:bwrap", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseSandboxSetting(tc.mode, tc.preset)
			if !errors.Is(err, ErrSandboxUnavailable) {
				t.Fatalf("ParseSandboxSetting(%q,%q) err=%v, want SANDBOX_UNAVAILABLE", tc.mode, tc.preset, err)
			}
			if !strings.Contains(err.Error(), "SANDBOX_UNAVAILABLE") {
				t.Fatalf("error should carry the SANDBOX_UNAVAILABLE code: %v", err)
			}
		})
	}
}

func TestParseModeAndPresetStrict(t *testing.T) {
	if _, err := ParseMode("bogus"); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("ParseMode(bogus)=%v, want unavailable", err)
	}
	if _, err := ParseMode("read-only"); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("ParseMode(read-only)=%v, want unavailable (preset is not a mode)", err)
	}
	if _, err := ParsePreset("bogus"); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("ParsePreset(bogus)=%v, want unavailable", err)
	}
	if p, err := ParsePreset(""); err != nil || p != PresetFull {
		t.Fatalf("ParsePreset(empty)=%q,%v want full", p, err)
	}
}

func TestResolveConfigPresetOnlyAndBogus(t *testing.T) {
	cfg, err := ResolveConfig(Config{Preset: PresetWorkspaceWrite})
	if err != nil || cfg.Mode != ModeOS || cfg.Preset != PresetWorkspaceWrite {
		t.Fatalf("preset-only resolve: %+v %v", cfg, err)
	}
	if _, err := ResolveConfig(Config{Mode: Mode("nope")}); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("bogus mode resolve: %v", err)
	}
	if _, err := ResolveConfig(Config{Mode: ModeOff, Preset: PresetReadOnly}); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("off+preset resolve: %v", err)
	}
}

func argsContain(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func argsJoined(args []string) string { return strings.Join(args, "\x00") }

func makeWorkspaceWithProtected(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	for _, name := range []string{".git", ".ssh"} {
		if err := os.Mkdir(filepath.Join(wd, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return wd
}

func TestDockerArgsPresetMatrix(t *testing.T) {
	wd := makeWorkspaceWithProtected(t)

	ro, err := dockerArgs(Config{Mode: ModeDocker, Preset: PresetReadOnly}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	if !argsContain(ro, "--network") || !argsContain(ro, "none") {
		t.Fatalf("read-only must disable networking: %v", ro)
	}
	if !argsContain(ro, "--read-only") || !argsContain(ro, "--cap-drop") || !argsContain(ro, "ALL") || !argsContain(ro, "no-new-privileges:true") {
		t.Fatalf("read-only must apply zero-trust container hardening: %v", ro)
	}
	if !argsContain(ro, wd+":/work:ro") {
		t.Fatalf("read-only must bind workspace ro: %v", ro)
	}

	ws, err := dockerArgs(Config{Mode: ModeDocker, Preset: PresetWorkspaceWrite}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	joined := argsJoined(ws)
	if !argsContain(ws, "--network") || !argsContain(ws, "none") {
		t.Fatalf("workspace-write must disable networking: %v", ws)
	}
	if !argsContain(ws, wd+":/work") || argsContain(ws, wd+":/work:ro") {
		t.Fatalf("workspace-write must bind workspace rw: %v", ws)
	}
	for _, name := range []string{".git", ".ssh"} {
		want := filepath.Join(wd, name) + ":/work/" + name + ":ro"
		if !argsContain(ws, want) {
			t.Fatalf("workspace-write must re-mount %s ro (want %q in %v)", name, want, ws)
		}
	}
	// .gnupg/.aws do not exist in the fixture and must not be mounted
	// (docker would create empty host directories for them).
	if strings.Contains(joined, "/work/.gnupg") {
		t.Fatalf("nonexistent protected paths must not be bind-mounted: %v", ws)
	}

	full, err := dockerArgs(Config{Mode: ModeDocker, Preset: PresetFull}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	if argsContain(full, "--network") {
		t.Fatalf("full must preserve the backend default (no --network none): %v", full)
	}
	if !argsContain(full, wd+":/work") {
		t.Fatalf("full must bind workspace rw: %v", full)
	}
	if strings.Contains(argsJoined(full), ":/work/.git:ro") {
		t.Fatalf("full must preserve the backend default (no protected overlays): %v", full)
	}
}

func TestBwrapArgsPresetMatrix(t *testing.T) {
	wd := makeWorkspaceWithProtected(t)

	ro, err := bwrapArgs(Config{Mode: ModeBwrap, Preset: PresetReadOnly}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	if !argsContain(ro, "--unshare-net") {
		t.Fatalf("bwrap must unshare network: %v", ro)
	}
	// The workspace must appear as a read-only bind and never a rw bind.
	roBind := false
	for i := 0; i+2 < len(ro); i++ {
		if ro[i] == "--ro-bind" && ro[i+1] == wd && ro[i+2] == wd {
			roBind = true
		}
		if ro[i] == "--bind" && ro[i+1] == wd {
			t.Fatalf("read-only must not rw-bind the workspace: %v", ro)
		}
	}
	if !roBind {
		t.Fatalf("read-only must ro-bind the workspace: %v", ro)
	}

	ws, err := bwrapArgs(Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	if !argsContain(ws, "--bind") || !argsContain(ws, wd) {
		t.Fatalf("workspace-write must rw-bind the workspace: %v", ws)
	}
	joined := argsJoined(ws)
	for _, name := range []string{".git", ".ssh"} {
		p := filepath.Join(wd, name)
		if !strings.Contains(joined, "--ro-bind\x00"+p+"\x00"+p) {
			t.Fatalf("workspace-write must ro-bind protected %s after the rw bind: %v", name, ws)
		}
	}
	if strings.Contains(joined, ".gnupg") {
		t.Fatalf("nonexistent protected paths must not be bound (bwrap would fail): %v", ws)
	}
	if !argsContain(ws, "--tmpfs") {
		t.Fatalf("workspace-write bwrap should give ephemeral /tmp scratch: %v", ws)
	}

	full, err := bwrapArgs(Config{Mode: ModeBwrap, Preset: PresetFull}, wd, "make test")
	if err != nil {
		t.Fatal(err)
	}
	if argsContain(full, "--tmpfs") {
		t.Fatalf("full must preserve the historical bwrap argv (no tmpfs): %v", full)
	}
	if !argsContain(full, "--unshare-net") {
		t.Fatalf("full bwrap historically unshares network: %v", full)
	}
}

func TestSeatbeltProfilePresetMatrix(t *testing.T) {
	wd := t.TempDir()

	full, err := seatbeltProfile(Config{Mode: ModeSeatbelt, Preset: PresetFull}, wd)
	if err != nil {
		t.Fatal(err)
	}
	if full != `(version 1)(allow default)(deny network*)` {
		t.Fatalf("full must preserve the historical seatbelt profile, got %s", full)
	}

	ro, err := seatbeltProfile(Config{Mode: ModeSeatbelt, Preset: PresetReadOnly}, wd)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"(deny network*)", "(deny file-write*)"} {
		if !strings.Contains(ro, want) {
			t.Fatalf("read-only seatbelt profile missing %s: %s", want, ro)
		}
	}

	ws, err := seatbeltProfile(Config{Mode: ModeSeatbelt, Preset: PresetWorkspaceWrite}, wd)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(wd)
	for _, want := range []string{
		"(deny network*)",
		"(deny file-write*)",
		fmt.Sprintf(`(allow file-write* (subpath "%s"))`, abs),
	} {
		if !strings.Contains(ws, want) {
			t.Fatalf("workspace-write seatbelt profile missing %q: %s", want, ws)
		}
	}
	for _, name := range ProtectedWorkspacePaths {
		want := fmt.Sprintf(`(deny file-write* (subpath "%s"))`, filepath.Join(abs, name))
		if !strings.Contains(ws, want) {
			t.Fatalf("workspace-write seatbelt profile must deny protected %s (%q): %s", name, want, ws)
		}
	}
	// Protected denies must come after the workspace allow so they win.
	if strings.LastIndex(ws, "(deny file-write*") <= strings.Index(ws, "(allow file-write* (subpath") {
		t.Fatalf("protected deny rules must follow the workspace allow: %s", ws)
	}
}

func TestMicrosandboxArgsRejectTighterPresets(t *testing.T) {
	for _, preset := range []Preset{PresetReadOnly, PresetWorkspaceWrite} {
		if _, err := microsandboxArgs(Config{Mode: ModeMicrosandbox, Preset: preset}, "true"); !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("microsandbox %s: %v, want SANDBOX_UNAVAILABLE", preset, err)
		}
	}
	args, err := microsandboxArgs(Config{Mode: ModeMicrosandbox, Preset: PresetFull}, "true")
	if err != nil || len(args) == 0 || args[0] != "run" {
		t.Fatalf("microsandbox full: %v %v", args, err)
	}
}

func TestCheckAvailablePlatformAndBinaryFailClosed(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	present := func(name string) (string, error) { return "/usr/bin/" + name, nil }

	cases := []struct {
		name    string
		cfg     Config
		goos    string
		lookup  func(string) (string, error)
		wantErr bool
	}{
		{"windows os backend", Config{Mode: ModeOS, Preset: PresetReadOnly}, "windows", present, true},
		{"bwrap on darwin", Config{Mode: ModeBwrap}, "darwin", present, true},
		{"seatbelt on linux", Config{Mode: ModeSeatbelt}, "linux", present, true},
		{"docker binary missing", Config{Mode: ModeDocker}, "linux", missing, true},
		{"bwrap binary missing", Config{Mode: ModeBwrap}, "linux", missing, true},
		{"seatbelt binary missing", Config{Mode: ModeSeatbelt}, "darwin", missing, true},
		{"msb tighter preset unsupported", Config{Mode: ModeMicrosandbox, Preset: PresetWorkspaceWrite}, "linux", present, true},
		{"docker present on windows", Config{Mode: ModeDocker, Preset: PresetWorkspaceWrite}, "windows", present, false},
		{"bwrap present on linux", Config{Mode: ModeBwrap, Preset: PresetReadOnly}, "linux", present, false},
		{"seatbelt present on darwin", Config{Mode: ModeSeatbelt, Preset: PresetWorkspaceWrite}, "darwin", present, false},
		{"off needs nothing", Config{Mode: ModeOff}, "windows", missing, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := ResolveConfig(tc.cfg)
			if err != nil {
				// Resolution failure is also fail-closed; the matrix
				// cases above are all resolvable, so treat as failure.
				t.Fatalf("resolve: %v", err)
			}
			err = checkAvailable(resolved, tc.goos, tc.lookup)
			if tc.wantErr && !errors.Is(err, ErrSandboxUnavailable) {
				t.Fatalf("checkAvailable err=%v, want SANDBOX_UNAVAILABLE", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkAvailable err=%v, want nil", err)
			}
		})
	}
}

func TestRunBogusBackendFailClosed(t *testing.T) {
	for _, cfg := range []Config{
		{Mode: Mode("bogus-backend")},
		{Mode: ModeDocker, Preset: Preset("bogus")},
		{Mode: ModeOff, Preset: PresetReadOnly},
	} {
		out, err := Run(context.Background(), cfg, t.TempDir(), "echo must-not-run")
		if !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("Run(%+v)=%q,%v want SANDBOX_UNAVAILABLE", cfg, out, err)
		}
	}
}

func TestRunMissingBinaryFailClosed(t *testing.T) {
	// An empty PATH makes every backend binary unfindable; the command must
	// be refused, not executed on the host.
	t.Setenv("PATH", t.TempDir())
	for _, cfg := range []Config{
		{Mode: ModeDocker, Preset: PresetReadOnly},
		{Mode: ModeMicrosandbox},
	} {
		if _, err := Run(context.Background(), cfg, t.TempDir(), "echo must-not-run"); !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("Run(%+v) with empty PATH: %v, want SANDBOX_UNAVAILABLE", cfg, err)
		}
	}
	if runtime.GOOS == "linux" {
		if _, err := Run(context.Background(), Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}, t.TempDir(), "echo must-not-run"); !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("bwrap with empty PATH: %v, want SANDBOX_UNAVAILABLE", err)
		}
	}
	if runtime.GOOS == "windows" {
		if _, err := Run(context.Background(), Config{Mode: ModeOS, Preset: PresetReadOnly}, t.TempDir(), "echo must-not-run"); !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("os backend on windows: %v, want SANDBOX_UNAVAILABLE", err)
		}
	}
}

func TestWiderPresetChain(t *testing.T) {
	if to, ok := WiderPreset(PresetReadOnly); !ok || to != PresetWorkspaceWrite {
		t.Fatalf("read-only wider = %q,%v", to, ok)
	}
	if to, ok := WiderPreset(PresetWorkspaceWrite); !ok || to != PresetFull {
		t.Fatalf("workspace-write wider = %q,%v", to, ok)
	}
	if _, ok := WiderPreset(PresetFull); ok {
		t.Fatal("full must have no wider step")
	}
	if _, ok := WiderPreset(Preset("bogus")); ok {
		t.Fatal("bogus preset must have no wider step")
	}
}

func denialRun(preset Preset) RunFunc {
	return func(_ context.Context, cfg Config, _, _ string) (string, error) {
		resolved, _ := ResolveConfig(cfg)
		if resolved.Preset == preset {
			return "touch: cannot touch 'x': Permission denied", fmt.Errorf("exit status 1")
		}
		return "ran at " + string(resolved.Preset), nil
	}
}

func TestRunWithEscalationApprovesOnce(t *testing.T) {
	approvals := 0
	var seen Escalation
	approve := func(_ context.Context, offer Escalation) (bool, error) {
		approvals++
		seen = offer
		return true, nil
	}
	cfg := Config{Mode: ModeDocker, Preset: PresetReadOnly}
	out, err := RunWithEscalation(context.Background(), cfg, t.TempDir(), "touch x", denialRun(PresetReadOnly), approve)
	if err != nil || out != "ran at workspace-write" {
		t.Fatalf("escalated run: %q %v", out, err)
	}
	if approvals != 1 {
		t.Fatalf("approver called %d times, want exactly 1", approvals)
	}
	if seen.From != PresetReadOnly || seen.To != PresetWorkspaceWrite || seen.Backend != ModeDocker {
		t.Fatalf("offer = %+v", seen)
	}

	// workspace-write escalates to full, still exactly once.
	approvals = 0
	cfg = Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}
	out, err = RunWithEscalation(context.Background(), cfg, t.TempDir(), "touch x", denialRun(PresetWorkspaceWrite), approve)
	if err != nil || out != "ran at full" || approvals != 1 {
		t.Fatalf("second-step escalation: %q %v approvals=%d", out, err, approvals)
	}
}

func TestRunWithEscalationDeclinedOrAbsentNeverRetries(t *testing.T) {
	runs := 0
	run := func(_ context.Context, cfg Config, _, _ string) (string, error) {
		runs++
		resolved, _ := ResolveConfig(cfg)
		if resolved.Preset == PresetReadOnly {
			return "Permission denied", fmt.Errorf("exit status 1")
		}
		return "wider", nil
	}
	cfg := Config{Mode: ModeDocker, Preset: PresetReadOnly}

	_, err := RunWithEscalation(context.Background(), cfg, t.TempDir(), "touch x", run, nil)
	var req *EscalationRequiredError
	if !errors.As(err, &req) {
		t.Fatalf("nil approver err=%v, want EscalationRequiredError", err)
	}
	if !errors.Is(err, ErrEscalationRequired) {
		t.Fatalf("err should wrap ErrEscalationRequired: %v", err)
	}
	if req.Offer.To != PresetWorkspaceWrite || runs != 1 {
		t.Fatalf("nil approver must not retry: offer=%+v runs=%d", req.Offer, runs)
	}

	_, err = RunWithEscalation(context.Background(), cfg, t.TempDir(), "touch x", run,
		func(context.Context, Escalation) (bool, error) { return false, nil })
	if !errors.As(err, &req) || runs != 2 {
		t.Fatalf("declined err=%v runs=%d, want typed offer and no retry", err, runs)
	}

	_, err = RunWithEscalation(context.Background(), cfg, t.TempDir(), "touch x", run,
		func(context.Context, Escalation) (bool, error) { return true, errors.New("gate broken") })
	if !errors.As(err, &req) || runs != 3 {
		t.Fatalf("approver error err=%v runs=%d, want typed offer and no retry", err, runs)
	}
}

func TestRunWithEscalationNoChainAndNoNonDenial(t *testing.T) {
	approvals := 0
	alwaysDenied := func(_ context.Context, cfg Config, _, _ string) (string, error) {
		resolved, _ := ResolveConfig(cfg)
		return "read-only file system", fmt.Errorf("denied at %s", resolved.Preset)
	}
	approve := func(context.Context, Escalation) (bool, error) { approvals++; return true, nil }
	_, err := RunWithEscalation(context.Background(), Config{Mode: ModeBwrap, Preset: PresetReadOnly}, t.TempDir(), "touch x", alwaysDenied, approve)
	if err == nil || approvals != 1 {
		t.Fatalf("err=%v approvals=%d, want one approval and one retry only", err, approvals)
	}
	var req *EscalationRequiredError
	if errors.As(err, &req) {
		t.Fatalf("second denial must be the raw retry failure, not a new offer: %v", err)
	}

	// Ordinary command failures are not sandbox denials: no offer.
	ordinary := func(context.Context, Config, string, string) (string, error) {
		return "command failed", fmt.Errorf("exit status 2")
	}
	if _, ok := OfferEscalation(Config{Mode: ModeDocker, Preset: PresetReadOnly}, "command failed", fmt.Errorf("exit status 2")); ok {
		t.Fatal("ordinary failure must not produce an escalation offer")
	}
	_ = ordinary

	// Full cannot widen.
	if _, ok := OfferEscalation(Config{Mode: ModeDocker, Preset: PresetFull}, "Permission denied", fmt.Errorf("exit status 1")); ok {
		t.Fatal("full must not produce an escalation offer")
	}
	// Unavailable is not a denial.
	if IsSandboxDenial("", unavailable("docker binary not found on PATH")) {
		t.Fatal("SANDBOX_UNAVAILABLE must not look like a denial")
	}
}

func TestBwrapIntegrationIfAvailable(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap integration is linux-only")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not available")
	}
	wd := makeWorkspaceWithProtected(t)
	// Probe: some CI kernels disable unprivileged user namespaces even
	// when the binary exists. Skip rather than fail there.
	if out, err := Run(context.Background(), Config{Mode: ModeBwrap, Preset: PresetFull}, wd, "true"); err != nil {
		t.Skipf("bwrap present but cannot execute here: %v (%s)", err, out)
	}
	if _, err := Run(context.Background(), Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}, wd, "touch marker.txt"); err != nil {
		t.Fatalf("workspace-write touch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wd, "marker.txt")); err != nil {
		t.Fatalf("workspace-write marker missing: %v", err)
	}
	if _, err := Run(context.Background(), Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}, wd, "touch .git/pwned"); err == nil {
		t.Fatal("workspace-write must not write into protected .git")
	}
	if _, err := os.Stat(filepath.Join(wd, ".git", "pwned")); !os.IsNotExist(err) {
		t.Fatalf("protected .git was written: %v", err)
	}
	if _, err := Run(context.Background(), Config{Mode: ModeBwrap, Preset: PresetReadOnly}, wd, "touch ro-marker.txt"); err == nil {
		t.Fatal("read-only must refuse workspace writes")
	}
	if _, err := os.Stat(filepath.Join(wd, "ro-marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("read-only write landed on host: %v", err)
	}
}
