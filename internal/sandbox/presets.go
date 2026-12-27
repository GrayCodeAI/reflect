package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Preset names how tightly a sandbox backend is constrained. Presets are
// opt-in: the default (host execution) is selected by mode "off", never by a
// preset. PresetFull is the backend's historical default behavior.
type Preset string

const (
	PresetReadOnly       Preset = "read-only"
	PresetWorkspaceWrite Preset = "workspace-write"
	PresetFull           Preset = "full"
)

// ProtectedWorkspacePaths are workspace-relative entries that stay read-only
// inside an otherwise writable sandbox root, where the backend supports
// per-path mounts/profiles. The list mirrors the protected entries in
// internal/sshworkspace (helper_linux.go protectedEntry: .git, .ssh,
// .gnupg) plus .aws, whose credentials pathsafe (internal/pathsafe
// BlockedPathSuffixes) already treats as sensitive.
var ProtectedWorkspacePaths = []string{".git", ".ssh", ".gnupg", ".aws"}

// normalizeToken lowercases a config token and folds "_" to "-" so
// workspace_write / read_only spellings work like the canonical names.
func normalizeToken(raw string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "_", "-")
}

// parsePresetToken recognizes preset tokens including the "readonly" alias
// used by tool presets. It reports false for non-preset tokens.
func parsePresetToken(raw string) (Preset, bool) {
	switch normalizeToken(raw) {
	case "read-only", "readonly":
		return PresetReadOnly, true
	case "workspace-write", "workspacewrite":
		return PresetWorkspaceWrite, true
	case "full":
		return PresetFull, true
	}
	return "", false
}

// parseModeToken recognizes backend mode tokens and their historical
// aliases. Empty maps to off. Unknown tokens report false (never silently
// off — see ParseMode).
func parseModeToken(raw string) (Mode, bool) {
	switch normalizeToken(raw) {
	case "":
		return ModeOff, true
	case "off":
		return ModeOff, true
	case "docker", "container":
		return ModeDocker, true
	case "microsandbox", "msb", "micro-vm", "microvm":
		return ModeMicrosandbox, true
	case "bwrap", "bubblewrap":
		return ModeBwrap, true
	case "seatbelt", "sandbox-exec":
		return ModeSeatbelt, true
	case "os", "auto":
		return ModeOS, true
	}
	return "", false
}

// ParseMode strictly parses a backend mode token. Unknown modes are an
// ErrSandboxUnavailable error: a requested sandbox that cannot be identified
// must never degrade to host execution.
func ParseMode(raw string) (Mode, error) {
	if mode, ok := parseModeToken(raw); ok {
		return mode, nil
	}
	return "", unavailable("unknown sandbox mode %q (want off, docker, microsandbox, bwrap, seatbelt, os)", raw)
}

// ParsePreset strictly parses a preset token. Empty means the default
// (full). Unknown presets are an ErrSandboxUnavailable error.
func ParsePreset(raw string) (Preset, error) {
	if strings.TrimSpace(raw) == "" {
		return PresetFull, nil
	}
	if preset, ok := parsePresetToken(raw); ok {
		return preset, nil
	}
	return "", unavailable("unknown sandbox preset %q (want read-only, workspace-write, full)", raw)
}

// WiderPreset returns the preset one step wider than p:
// read-only -> workspace-write -> full. Full has no wider step.
func WiderPreset(p Preset) (Preset, bool) {
	preset, ok := parsePresetToken(string(p))
	if !ok {
		return "", false
	}
	switch preset {
	case PresetReadOnly:
		return PresetWorkspaceWrite, true
	case PresetWorkspaceWrite:
		return PresetFull, true
	}
	return "", false
}

// ParseSandboxSetting parses the user-facing sandbox selection: a mode
// token, a preset token (selecting the os backend with that preset), a
// "mode:preset" pair (either order), plus an optional explicit preset
// field. Contradictions (explicit off plus a preset, conflicting embedded
// and explicit presets, unknown tokens) fail closed with
// ErrSandboxUnavailable.
func ParseSandboxSetting(modeRaw, presetRaw string) (Config, error) {
	var explicitPreset Preset
	hasExplicitPreset := false
	if strings.TrimSpace(presetRaw) != "" {
		parsed, err := ParsePreset(presetRaw)
		if err != nil {
			return Config{}, err
		}
		explicitPreset = parsed
		hasExplicitPreset = true
	}

	withPreset := func(mode Mode, preset Preset) (Config, error) {
		if hasExplicitPreset && explicitPreset != preset {
			return Config{}, unavailable("sandbox preset %q conflicts with explicit preset %q", preset, explicitPreset)
		}
		return Config{Mode: mode, Preset: preset}, nil
	}

	modePart := strings.TrimSpace(modeRaw)
	if strings.Contains(modePart, ":") {
		left, right, _ := strings.Cut(modePart, ":")
		left, right = strings.TrimSpace(left), strings.TrimSpace(right)
		if left == "" || right == "" || strings.Contains(right, ":") {
			return Config{}, unavailable("invalid sandbox value %q (want mode, preset, or mode:preset)", modeRaw)
		}
		if mode, ok := parseModeToken(left); ok && mode != ModeOff {
			if preset, ok := parsePresetToken(right); ok {
				return withPreset(mode, preset)
			}
			return Config{}, unavailable("unknown sandbox preset %q in %q", right, modeRaw)
		}
		if preset, ok := parsePresetToken(left); ok {
			if mode, ok := parseModeToken(right); ok && mode != ModeOff {
				return withPreset(mode, preset)
			}
			return Config{}, unavailable("unknown sandbox mode %q in %q", right, modeRaw)
		}
		return Config{}, unavailable("unknown sandbox value %q (want mode:preset)", modeRaw)
	}

	if modePart == "" {
		if hasExplicitPreset {
			return Config{Mode: ModeOS, Preset: explicitPreset}, nil
		}
		return Config{Mode: ModeOff, Preset: PresetFull}, nil
	}
	if preset, ok := parsePresetToken(modePart); ok {
		return withPreset(ModeOS, preset)
	}
	mode, ok := parseModeToken(modePart)
	if !ok {
		return Config{}, unavailable("unknown sandbox mode %q (want off, docker, microsandbox, bwrap, seatbelt, os, a preset such as workspace-write, or mode:preset)", modeRaw)
	}
	if mode == ModeOff {
		if hasExplicitPreset {
			return Config{}, unavailable("sandbox preset %q conflicts with sandbox mode off (host execution is selected by omitting the preset)", explicitPreset)
		}
		return Config{Mode: ModeOff, Preset: PresetFull}, nil
	}
	preset := PresetFull
	if hasExplicitPreset {
		preset = explicitPreset
	}
	return Config{Mode: mode, Preset: preset}, nil
}

// ResolveConfig canonicalizes a raw Config: it parses mode/preset tokens
// (including a preset named in the mode slot), defaults an empty preset to
// full, and selects the os backend for preset-only configs. Unknown or
// contradictory values fail closed with ErrSandboxUnavailable.
func ResolveConfig(cfg Config) (Config, error) {
	resolved, err := ParseSandboxSetting(string(cfg.Mode), string(cfg.Preset))
	if err != nil {
		return Config{}, err
	}
	resolved.Image = strings.TrimSpace(cfg.Image)
	return resolved, nil
}

// existingProtectedPaths returns the protected workspace entries that exist
// under workdir. Backends must only bind-mount entries that exist: docker
// would otherwise create empty host directories and bwrap would fail on a
// nonexistent source.
func existingProtectedPaths(workdir string) []string {
	var out []string
	for _, name := range ProtectedWorkspacePaths {
		if _, err := os.Stat(filepath.Join(workdir, name)); err == nil {
			out = append(out, name)
		}
	}
	return out
}

func resolvedPreset(cfg Config) (Preset, error) {
	resolved, err := ResolveConfig(cfg)
	if err != nil {
		return "", err
	}
	return resolved.Preset, nil
}

func resolvedImage(cfg Config) string {
	if image := strings.TrimSpace(cfg.Image); image != "" {
		return image
	}
	return DefaultImage
}

// dockerArgs builds the docker argv for a preset. read-only binds the
// workspace read-only; workspace-write binds it read-write with protected
// entries re-mounted read-only, linked worktree gitdir mounted when applicable,
// networking disabled, and zero-trust kernel/resource limits applied; full
// preserves the historical backend default (read-write bind, networking unrestricted).
func dockerArgs(cfg Config, workdir, command string) ([]string, error) {
	preset, err := resolvedPreset(cfg)
	if err != nil {
		return nil, err
	}
	args := []string{"run", "--rm"}
	if preset != PresetFull {
		args = append(
			args,
			"--network", "none",
			"--read-only",
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges:true",
			"--pids-limit", "256",
			"--memory", "2g",
			"--cpus", "2",
			"--tmpfs", "/tmp:rw,noexec,nosuid,size=256m",
		)
	}
	mount := workdir + ":/work"
	if preset == PresetReadOnly {
		mount += ":ro"
	}
	args = append(args, "-v", mount, "-w", "/work")
	if preset == PresetWorkspaceWrite {
		if lw, ok := ResolveLinkedWorktree(workdir); ok {
			args = append(args, "-v", lw.Common+":"+lw.Common)
		}
		for _, name := range existingProtectedPaths(workdir) {
			args = append(args, "-v", filepath.Join(workdir, name)+":/work/"+name+":ro")
		}
	}
	args = append(args, resolvedImage(cfg), "sh", "-c", command)
	return args, nil
}

// bwrapArgs builds the bubblewrap argv for a preset. The root filesystem is
// always read-only and the network namespace is always unshared (the
// historical bwrap posture, including for full). read-only additionally
// read-only-binds the workspace; workspace-write read-write-binds it with
// protected entries re-bound read-only. read-only/workspace-write get an
// ephemeral tmpfs /tmp (discarded with the sandbox, never host-visible).
func bwrapArgs(cfg Config, workdir, command string) ([]string, error) {
	preset, err := resolvedPreset(cfg)
	if err != nil {
		return nil, err
	}
	args := []string{"--ro-bind", "/", "/"}
	if preset == PresetReadOnly || preset == PresetWorkspaceWrite {
		// Ephemeral scratch. This must precede the workspace bind: when
		// the workspace lives under /tmp, a later tmpfs would shadow it.
		args = append(args, "--tmpfs", "/tmp")
	}
	switch preset {
	case PresetReadOnly:
		args = append(args, "--ro-bind", workdir, workdir)
	case PresetWorkspaceWrite:
		args = append(args, "--bind", workdir, workdir)
		if lw, ok := ResolveLinkedWorktree(workdir); ok {
			args = append(args, "--bind", lw.Common, lw.Common)
		}
		for _, name := range existingProtectedPaths(workdir) {
			args = append(args, "--ro-bind", filepath.Join(workdir, name), filepath.Join(workdir, name))
		}
	default: // full: historical backend default
		args = append(args, "--bind", workdir, workdir)
	}
	// Processes of its own: a command can neither see nor stop the user's other
	// programs, and what it leaves running ends with it.
	args = append(args, "--dev", "/dev", "--proc", "/proc", "--unshare-net", "--unshare-pid", "--die-with-parent")
	args = append(args, "--chdir", workdir, "sh", "-c", command)
	return args, nil
}

// microsandboxArgs builds the msb argv. The known microsandbox CLI exposes
// no read-only mount or network toggle, so only the full preset can be
// enforced; tighter presets fail closed instead of running weaker than
// requested.
func microsandboxArgs(cfg Config, command string) ([]string, error) {
	preset, err := resolvedPreset(cfg)
	if err != nil {
		return nil, err
	}
	if preset != PresetFull {
		return nil, unavailable("microsandbox backend cannot enforce preset %q (its CLI exposes no read-only mount or network toggle); use docker, bwrap, or seatbelt", preset)
	}
	return []string{"run", resolvedImage(cfg), "--", "sh", "-c", command}, nil
}

// seatbeltEscape escapes a path for an SBPL double-quoted string literal.
func seatbeltEscape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return s
}

// seatbeltProfile builds the sandbox-exec profile for a preset. full
// preserves the historical profile (deny network only, filesystem
// unrestricted). read-only denies all file writes (except the /dev/null
// sink). workspace-write denies file writes except under the workspace,
// and denies writes to protected entries inside it (later, more specific
// rules win in SBPL).
func seatbeltProfile(cfg Config, workdir string) (string, error) {
	preset, err := resolvedPreset(cfg)
	if err != nil {
		return "", err
	}
	if preset == PresetFull {
		return `(version 1)(allow default)(deny network*)`, nil
	}
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return "", unavailable("cannot resolve workspace path for seatbelt profile: %v", err)
	}
	if strings.ContainsAny(abs, "\x00\n\r") {
		return "", unavailable("workspace path %q cannot be encoded in a seatbelt profile", abs)
	}
	quoted := seatbeltEscape(abs)
	var b strings.Builder
	b.WriteString(`(version 1)(allow default)(deny network*)(deny file-write*)`)
	b.WriteString(`(allow file-write* (literal "/dev/null"))`)
	if preset == PresetWorkspaceWrite {
		fmt.Fprintf(&b, `(allow file-write* (subpath "%s"))`, quoted)
		if lw, ok := ResolveLinkedWorktree(workdir); ok && !strings.ContainsAny(lw.Common, "\x00\n\r") {
			fmt.Fprintf(&b, `(allow file-write* (subpath "%s"))`, seatbeltEscape(lw.Common))
		}
		for _, name := range ProtectedWorkspacePaths {
			fmt.Fprintf(&b, `(deny file-write* (subpath "%s"))`, seatbeltEscape(filepath.Join(abs, name)))
		}
	}
	return b.String(), nil
}

// Escalation describes the single one-step-wider retry offered after a
// sandbox denial. It is the typed hook hosts use to gate the retry behind
// their existing approval mechanism.
type Escalation struct {
	From    Preset `json:"from"`
	To      Preset `json:"to"`
	Backend Mode   `json:"backend,omitempty"`
	Reason  string `json:"reason"`
}

// Approver decides whether a sandbox escalation retry may proceed. It is
// called at most once per RunWithEscalation. Returning false or an error
// keeps the original denial; the command is never retried unapproved.
type Approver func(ctx context.Context, offer Escalation) (bool, error)

// RunFunc executes a command under cfg. It matches Run's signature and is a
// seam for tests and for hosts that wrap execution.
type RunFunc func(ctx context.Context, cfg Config, workdir, command string) (string, error)

// ErrEscalationRequired marks a denial for which a wider retry exists but
// has not been approved.
var ErrEscalationRequired = errors.New("SANDBOX_ESCALATION_REQUIRED")

// EscalationRequiredError is returned (wrapped, via errors.As) when a
// sandboxed command was denied and a one-step-wider retry is available but
// was not approved (no approver configured, declined, or approver error).
// It carries the original denial output and error.
type EscalationRequiredError struct {
	Offer  Escalation
	Output string
	Err    error
}

func (e *EscalationRequiredError) Error() string {
	return fmt.Sprintf("%s: sandbox denied the command under preset %q; retrying one step wider (%s -> %s) requires approval: %v",
		ErrEscalationRequired, e.Offer.From, e.Offer.From, e.Offer.To, e.Err)
}

func (e *EscalationRequiredError) Unwrap() []error {
	return []error{ErrEscalationRequired, e.Err}
}

// sandboxDenialMarkers are output/error substrings that indicate the sandbox
// (rather than the command) refused the operation.
var sandboxDenialMarkers = []string{
	"permission denied",
	"operation not permitted",
	"not permitted",
	"read-only file system",
	"readonly file system",
	"sandbox",
	"seatbelt",
	"bwrap",
	"network is unreachable",
	"network unreachable",
	"name or service not known",
	"could not resolve host",
	"temporary failure in name resolution",
}

// denialReason returns the matched marker, or "" if the failure does not
// look like a sandbox denial.
func denialReason(output string, err error) string {
	if err == nil || errors.Is(err, ErrSandboxUnavailable) {
		return ""
	}
	text := strings.ToLower(output + " " + err.Error())
	for _, marker := range sandboxDenialMarkers {
		if strings.Contains(text, marker) {
			return marker
		}
	}
	return ""
}

// IsSandboxDenial reports whether a failed sandboxed run looks like a
// sandbox refusal (filesystem or network) rather than an ordinary command
// failure. Unavailable-sandbox errors are not denials: widening the preset
// cannot fix a missing backend.
func IsSandboxDenial(output string, err error) bool {
	return denialReason(output, err) != ""
}

// OfferEscalation computes the one-step-wider escalation for a failed
// sandboxed run, if any. It reports false for full, for non-denial failures,
// and for invalid configs.
func OfferEscalation(cfg Config, output string, err error) (Escalation, bool) {
	resolved, resolveErr := ResolveConfig(cfg)
	if resolveErr != nil {
		return Escalation{}, false
	}
	to, ok := WiderPreset(resolved.Preset)
	if !ok {
		return Escalation{}, false
	}
	reason := denialReason(output, err)
	if reason == "" {
		return Escalation{}, false
	}
	return Escalation{From: resolved.Preset, To: to, Backend: resolved.Mode, Reason: reason}, true
}

// RunWithEscalation runs the command under cfg and, only if the sandbox
// itself denied it, offers exactly one approval-gated retry one preset step
// wider on the same backend. The approver is called at most once and the
// retry happens at most once (no chain to full, no retry after a declined
// or failed approval). A nil approver never widens: the caller receives an
// EscalationRequiredError describing the available offer.
func RunWithEscalation(ctx context.Context, cfg Config, workdir, command string, run RunFunc, approve Approver) (string, error) {
	if run == nil {
		run = Run
	}
	out, err := run(ctx, cfg, workdir, command)
	if err == nil {
		return out, nil
	}
	offer, ok := OfferEscalation(cfg, out, err)
	if !ok {
		return out, err
	}
	if approve == nil {
		return out, &EscalationRequiredError{Offer: offer, Output: out, Err: err}
	}
	approved, approveErr := approve(ctx, offer)
	if approveErr != nil {
		return out, &EscalationRequiredError{Offer: offer, Output: out, Err: errors.Join(err, approveErr)}
	}
	if !approved {
		return out, &EscalationRequiredError{Offer: offer, Output: out, Err: err}
	}
	wider := cfg
	wider.Preset = offer.To
	if offer.Backend != "" {
		wider.Mode = offer.Backend
	}
	return run(ctx, wider, workdir, command)
}
