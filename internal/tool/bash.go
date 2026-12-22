package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/env"
	homepkg "github.com/GrayCodeAI/reflect/internal/home"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

// dangerousCommands are commands that should ALWAYS be blocked.
var dangerousCommands = map[string]bool{
	"rm": true, "rmdir": true, "mkfs": true, "dd": true,
	"shred": true, "wipefs": true,
}

// dangerousPatterns catches structural patterns that bypass simple word matching.
var dangerousSubstrings = []string{
	"rm -rf /", "rm -rf /*",
	"rm -rf ~", "rm -rf .",
	":(){ :|:& };:", // fork bomb
	"chmod -r 777 /",
	"> /dev/sd", "> /dev/nv",
}

// tildeUserRe matches a ~username reference (e.g. ~root/, ~alice ) so it can be
// expanded to that user's home directory. The current-user forms (~ and ~/)
// are handled separately above.
var tildeUserRe = regexp.MustCompile(`~([a-zA-Z_][a-zA-Z0-9_-]*)(/|\s|$)`)

// normalizeCommand normalizes a command to prevent trivial bypass of
// dangerous-command detection. It expands tilde and collapses repeated root globs.
func normalizeCommand(cmd string) string {
	homeDir := homepkg.MustDir()
	// Expand ~/ and ~ to the user's home directory
	if homeDir != "" {
		cmd = strings.ReplaceAll(cmd, "~/", homeDir+"/")
		if strings.HasPrefix(cmd, "~") && (len(cmd) == 1 || cmd[1] == ' ' || cmd[1] == '\t') {
			cmd = homeDir + cmd[1:]
		}
	}
	// Expand ~username/ references to the real home directory so a command
	// targeting another user's home (e.g. "rm -rf ~root") is normalized to its
	// concrete path before dangerous-command detection runs, instead of being
	// left as an unexpanded tilde the checks would miss.
	cmd = tildeUserRe.ReplaceAllStringFunc(cmd, func(m string) string {
		sub := tildeUserRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		if u, err := user.Lookup(sub[1]); err == nil && u.HomeDir != "" {
			return u.HomeDir + sub[2]
		}
		return m
	})
	// NOTE: we deliberately do NOT collapse "/*" to "/" here. The dangerous
	// patterns list already includes both "rm -rf /" and "rm -rf /*" as
	// literals, so collapsing is redundant for detection. Worse, it destroys
	// legitimate globs (e.g. "ls src/*") and creates false negatives
	// (e.g. "rm -rf /home/user/*" -> "rm -rf /home/user/", matching neither
	// pattern). Detection operates on the raw command; leave it intact.
	return cmd
}

// shellFunctionRe matches shell function definitions (bash/zsh): "name() {" or "name () {"
var shellFunctionRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\s*\(\s*\)`)

// varExpansionRe matches variable expansion used as a command: $cmd, ${cmd}, etc.
var varExpansionRe = regexp.MustCompile(`^\$[{(]?[a-zA-Z_][a-zA-Z0-9_]*[)}]?$`)

// suspiciousPatterns indicate commands that need extra scrutiny (force permission prompt).
var suspiciousPatterns = []string{
	"eval ", "exec ", "$(", "`", // command substitution / eval
	"| sh", "| bash", "| zsh", // pipe to shell
	"|sh", "|bash", "|zsh", // pipe to shell (no space)
	"sudo ", "su -", // privilege escalation
	"curl ", "wget ", // network downloads (when piped)
	"> /", ">> /", // writing to absolute paths
	"git push --force", "git reset --hard",
	"DROP ", "DELETE FROM", "TRUNCATE ", // SQL
}

// zshDangerousCommands are Zsh-specific commands that can bypass security checks.
var zshDangerousCommands = map[string]bool{
	"zmodload": true, "emulate": true,
	"sysopen": true, "sysread": true, "syswrite": true, "sysseek": true,
	"zpty": true, "ztcp": true, "zsocket": true,
	"zf_rm": true, "zf_mv": true, "zf_ln": true, "zf_chmod": true,
	"zf_chown": true, "zf_mkdir": true, "zf_rmdir": true, "zf_chgrp": true,
}

// Pre-compiled regexes for performance.
var (
	zshEqualsExpansionRe    = regexp.MustCompile(`(?:^|[\s;&|])=[a-zA-Z_]`)
	ifsInjectionRe          = regexp.MustCompile(`\$IFS|\$\{[^}]*IFS`)
	procEnvironRe           = regexp.MustCompile(`/proc/.*environ`)
	envDumpRe               = regexp.MustCompile(`(?i)(^|[;&|]\s*|\s)(printenv|env)(\s|$)`)
	reflectEnvReadRe        = regexp.MustCompile(`(?i)\b(cat|type|head|less|more|dd)\b[^\n;|]*\.reflect/(env|\.env)\b`)
	apiKeyEchoRe            = regexp.MustCompile(`(?i)\becho\s+[^\n;|]*\$?(ANTHROPIC|OPENAI|OPENROUTER|GEMINI|GROK|XAI)_API_KEY`)
	ansiCQuotingRe          = regexp.MustCompile(`\$'[^']*'`)
	localeQuotingRe         = regexp.MustCompile(`\$"[^"]*"`)
	emptyQuotePairRe        = regexp.MustCompile(`(?:''|"")+\s*-`)
	consecutiveQuotesRe     = regexp.MustCompile(`(?:^|\s)['"]{3,}`)
	heredocSubstitutionRe   = regexp.MustCompile(`\$\(.*<<`)
	commandSubstitutionRe   = regexp.MustCompile(`\$\(`)
	heredocRe               = regexp.MustCompile(`<<`)
	gitCommitRe             = regexp.MustCompile(`^git\s+commit\s+[^;&|$<>()\n\r]*?-m\s+["']([^"']+)["']\s*$`)
	zmodloadRe              = regexp.MustCompile(`\bzmodload\b`)
	processSubstitutionRe   = regexp.MustCompile(`<\(|>\(|=\(`)
	consecutiveQuotesExecRe = regexp.MustCompile(`['"]{3,}`)
)

var commandSubstitutionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`<\(`),              // process substitution <()
	regexp.MustCompile(`>\(`),              // process substitution >()
	regexp.MustCompile(`=\(`),              // zsh process substitution =()
	regexp.MustCompile(`\$\(`),             // $() command substitution
	regexp.MustCompile(`\$\{`),             // ${} parameter substitution
	regexp.MustCompile(`\$\[`),             // $[] legacy arithmetic expansion
	regexp.MustCompile(`~\[`),              // zsh-style parameter expansion
	regexp.MustCompile(`\(\+`),             // zsh glob qualifier with command execution
	regexp.MustCompile(`\}\s*always\s*\{`), // zsh always block
}

// limitedWriter is an io.Writer that caps the total bytes stored in its
// internal buffer. Once the limit is reached, subsequent writes are silently
// discarded (but still counted). This prevents unbounded memory growth from
// commands that produce huge output (e.g., cat /dev/urandom, yes) — the
// command continues to run and is eventually killed by the context timeout,
// but the process memory stays bounded.
type limitedWriter struct {
	mu       sync.Mutex // a job is read while its command still writes
	buf      bytes.Buffer
	maxBytes int
}

func (w *limitedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() >= w.maxBytes {
		return len(p), nil // silently discard, keep the command unblocked
	}
	remaining := w.maxBytes - w.buf.Len()
	if len(p) > remaining {
		w.buf.Write(p[:remaining])
		return len(p), nil
	}
	return w.buf.Write(p)
}

type ShellProvider func(ctx context.Context, workspace, command string) (string, error)

// BashTool dispatches after shell policy checks. A host may supply a workspace
// shell or an explicit sandbox. Existing sandbox settings take precedence.
type BashTool struct {
	Backend ShellProvider
	Sandbox sandbox.Config
	// IsolatedRemote describes a per-call filesystem separate from the host.
	IsolatedRemote bool
}

func (BashTool) Name() string      { return "Bash" }
func (BashTool) RiskLevel() string { return "high" }
func (BashTool) Aliases() []string { return []string{"bash"} }
func (b BashTool) Description() string {
	if b.IsolatedRemote {
		return "Run Bash in a fresh remote sandbox. The local workspace is unavailable and files last for this call only."
	}
	return "Run a shell command."
}

// Schema returns the typed input schema for Bash. Both Parameters() and the
// validator read from this single source of truth, so they cannot diverge.
func (BashTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"command":           {Type: "string", Description: "The shell command to run"},
			"timeout":           {Type: "integer", Description: "Timeout in seconds (default 120)", Default: 120},
			"run_in_background": {Type: "boolean", Description: "Run command in the background and return a task_id for TaskOutput/TaskStop"},
		},
		Required: []string{"command"},
	}
}

func (BashTool) Parameters() map[string]interface{} {
	return bashSchema.ToJSONSchema()
}

// bashSchema is the single source of truth for Bash's input schema.
var bashSchema = BashTool{}.Schema()

func IsSuspicious(command string) bool {
	// Whole-command checks that apply regardless of segmentation
	if strings.Contains(command, "\r") {
		return true
	}
	if ifsInjectionRe.MatchString(command) {
		return true
	}
	if procEnvironRe.MatchString(command) {
		return true
	}
	if ansiCQuotingRe.MatchString(command) {
		return true
	}
	if localeQuotingRe.MatchString(command) {
		return true
	}
	if emptyQuotePairRe.MatchString(command) {
		return true
	}
	if consecutiveQuotesRe.MatchString(command) {
		return true
	}
	if commandSubstitutionRe.MatchString(command) && heredocRe.MatchString(command) {
		return true
	}
	// Credential files the file tools block (SSH keys, .env, …) must also
	// force scrutiny when referenced through the shell.
	if CommandReferencesSensitivePath(command) != "" {
		return true
	}

	// Check full command for patterns that span operators (e.g. "| bash")
	lower := strings.ToLower(command)
	for _, pat := range suspiciousPatterns {
		if strings.Contains(lower, strings.ToLower(pat)) {
			return true
		}
	}

	// Check each segment independently
	for _, seg := range SegmentCommand(command) {
		if isSegmentSuspicious(seg) {
			return true
		}
	}
	return false
}

// isSegmentSuspicious checks a single command segment for suspicious patterns.
func isSegmentSuspicious(segment string) bool {
	segment = normalizeCommand(segment)
	lower := strings.ToLower(segment)

	for _, pat := range dangerousSubstrings {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	for _, pat := range suspiciousPatterns {
		if strings.Contains(lower, strings.ToLower(pat)) {
			return true
		}
	}
	for _, re := range commandSubstitutionPatterns {
		if re.MatchString(segment) {
			return true
		}
	}
	if zshEqualsExpansionRe.MatchString(segment) {
		return true
	}
	words := strings.Fields(segment)
	for _, word := range words {
		base := strings.TrimLeft(word, "\\/")
		base = strings.TrimSpace(base)
		if zshDangerousCommands[base] {
			return true
		}
	}
	// Block shell function definitions (bypasses dangerousCommands check)
	if shellFunctionRe.MatchString(segment) {
		return true
	}
	// Block variable expansion used as a command (e.g. $cmd -rf /)
	if len(words) > 0 && varExpansionRe.MatchString(words[0]) {
		return true
	}
	// Block `command` builtin with dangerous commands
	if len(words) > 1 && words[0] == "command" {
		cmdBase := words[1]
		if i := strings.LastIndex(cmdBase, "/"); i >= 0 {
			cmdBase = cmdBase[i+1:]
		}
		if dangerousCommands[cmdBase] {
			return true
		}
	}
	if len(words) > 0 {
		base := words[0]
		if i := strings.LastIndex(base, "/"); i >= 0 {
			base = base[i+1:]
		}
		base = strings.TrimLeft(base, "\\")
		if dangerousCommands[base] {
			return true
		}
	}
	return false
}

// hardDenySubstrings is the strict subset of suspiciousPatterns that should
// always be hard-blocked even in contexts where the permission-system prompt
// is bypassed (e.g. run_in_background=true, --dangerously-skip-permissions).
// Kept narrow on purpose: it excludes "writing to absolute paths" and
// "curl/wget" which are common in legitimate agent workflows.
var hardDenySubstrings = []string{
	"eval ",
	"exec ",
	"$(",
	"`",
	"| sh",
	"| bash",
	"| zsh",
	"|sh",
	"|bash",
	"|zsh",
	"sudo ",
	"su -",
}

// isHardDeny returns true if the command contains a hard-deny substring.
// Used to gate command-substitution, eval, and pipe-to-shell patterns
// that should never execute without a human approval, even in background mode.
func isHardDeny(command string) bool {
	lower := strings.ToLower(command)
	for _, pat := range hardDenySubstrings {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	// Reading credential files must never run without a human in the loop;
	// in prompt-bypassing contexts that means a hard block.
	return CommandReferencesSensitivePath(command) != ""
}

// IsSafeGitCommit checks if a git commit command is safe.
// Git commits with simple quoted messages are considered safe.
func IsSafeGitCommit(command string) bool {
	// Only allow git commit with simple quoted message
	// Note: backtick is excluded from the character class for security
	match := gitCommitRe.FindStringSubmatch(command)
	if match == nil {
		return false
	}
	// Check for suspicious content in the message
	msg := match[1]
	return !strings.Contains(msg, "$(") && !strings.Contains(msg, "`") && !strings.Contains(msg, "${")
}

func (b BashTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	var p struct {
		Command         string `json:"command"`
		Timeout         int    `json:"timeout"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if err := json.Unmarshal(input, &p); err != nil {
		return "", err
	}
	// Shared safety stack: destructive-command, AST, and obfuscation checks.
	if err := validateShellCommand(ctx, p.Command); err != nil {
		return "", err
	}

	// Explore/plan hard gate: background bash can still mutate via
	// long-running processes; deny. The read-only allowlist itself is
	// enforced inside validateShellCommand.
	if tc := GetToolContext(ctx); tc != nil && tc.ReadOnlyBash && p.RunInBackground {
		return "", fmt.Errorf("blocked (explore/plan read-only bash): run_in_background is not allowed")
	}
	if tc := GetToolContext(ctx); tc != nil && tc.ReadOnlyBash {
		p.Command = readOnlyGitPrelude + p.Command
	}

	// Apply per-tool timeout from safety config, allow explicit override.
	timeout := time.Duration(p.Timeout) * time.Second
	if timeout == 0 {
		timeout = ToolTimeout("Bash")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Sandbox: when enabled, run the command inside a container/OS sandbox
	// with the working directory bind-mounted. Resolution is fail-closed:
	// an unknown mode/preset from env, settings, or the profile returns
	// SANDBOX_UNAVAILABLE here instead of degrading to host execution.
	sbCfg, err := resolveBashSandboxConfigCtx(ctx, b.Sandbox)
	if err != nil {
		return "", err
	}
	if b.IsolatedRemote && sandbox.Enabled(sbCfg) {
		return "", fmt.Errorf("remote shell cannot run while a local sandbox is required")
	}
	if (sandbox.Enabled(sbCfg) || b.Backend != nil) && p.RunInBackground {
		return "", fmt.Errorf("background commands are unavailable with a sandbox or custom shell backend; run the command in the foreground")
	}
	if sandbox.Enabled(sbCfg) || b.Backend != nil {
		workdir := ""
		if tc := GetToolContext(ctx); tc != nil {
			workdir = tc.WorkingDir
		}
		if workdir == "" {
			workdir, _ = os.Getwd()
		}
		// Match host Bash semantics even when the sandbox transport uses sh.
		var out string
		var err error
		if sandbox.Enabled(sbCfg) {
			// A sandbox denial may be retried exactly once, one preset
			// step wider, only through the session permission check
			// (the existing approval seam, wired in the engine). With
			// no permission check configured the denial stands and the
			// typed escalation offer is surfaced instead.
			approve := bashEscalationApprover(ctx, p.Command)
			out, err = sandbox.RunWithEscalation(ctx, sbCfg, workdir, bashSandboxCommand(p.Command), sandbox.Run, approve)
		} else {
			out, err = b.Backend(ctx, workdir, p.Command)
		}
		result := strings.TrimSpace(out)
		result = TruncateOutput(result)
		var escalationRequired *sandbox.EscalationRequiredError
		if errors.As(err, &escalationRequired) || errors.Is(err, sandbox.ErrSandboxUnavailable) {
			// Keep the SANDBOX_UNAVAILABLE / SANDBOX_ESCALATION_REQUIRED
			// code as the tool error instead of an "exit code:" wrapper.
			return result, err
		}
		return bashExecutionResult(ctx, result, err)
	}

	if p.RunInBackground {
		id, err := startBackgroundBash(ctx, p.Command, "bash", []string{"-o", "pipefail", "-c", p.Command})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Started background task %s. Use TaskOutput with task_id=%q to read output, or TaskStop to stop it.", id, id), nil
	}

	cmd := exec.CommandContext(ctx, "bash", "-o", "pipefail", "-c", p.Command) // #nosec G204 -- command parsed from tool-configured command string (lint/test command)
	// Never pass provider API keys to the child: the guard regexes block
	// obvious dumps, but any process the agent runs can otherwise read
	// ANTHROPIC_API_KEY etc. from the inherited environment.
	cmd.Env = env.SubprocessEnv()
	// Put the child in its own process group so we can kill the whole tree
	// (including grandchildren spawned by the shell) via kill(-pgid).
	setCmdProcessGroup(cmd)
	if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
		cmd.Dir = tc.WorkingDir
	}
	// Use a limitedWriter to cap output at MaxOutputBytes instead of
	// CombinedOutput, which buffers the entire output in memory. A command
	// like `yes` or `cat /dev/urandom` can produce GBs before the timeout
	// kills it; the limitedWriter keeps memory bounded while the command
	// continues to run (writes are silently discarded after the cap).
	var lw limitedWriter
	// Cap one byte above MaxOutputBytes so that TruncateOutput's > branch
	// fires when the cap is reached. At exactly MaxOutputBytes (no discard)
	// TruncateOutput returns unchanged, which is correct.
	lw.maxBytes = MaxOutputBytes + 1
	cmd.Stdout = &lw
	cmd.Stderr = &lw
	err = cmd.Run()
	result := lw.String()

	// Apply safety output truncation (50KB) — the limitedWriter may have
	// captured up to MaxOutputBytes (500KB), so we still truncate for the
	// final result returned to the model.
	result = TruncateOutput(result)
	result = strings.TrimRight(result, "\n")

	return bashExecutionResult(ctx, result, err)
}

func bashExecutionResult(ctx context.Context, output string, err error) (string, error) {
	if err == nil {
		// ACI: a successful command that printed nothing says so
		// explicitly instead of returning an empty string.
		return ShapeEmptyOutput(output), nil
	}
	if ctx.Err() != nil {
		return output, ctx.Err()
	}
	return output, fmt.Errorf("exit code: %w", err)
}

// resolveBashSandboxConfig resolves the effective sandbox config for a Bash
// call, preserving the historical precedence: REFLECT_SANDBOX /
// REFLECT_SANDBOX_PRESET env, overridden by settings sandbox /
// sandbox_preset when set, overridden (as a fallback only, when neither
// enabled a sandbox) by the harness-profile sandbox injected on the tool.
// Every layer is parsed strictly — an unknown mode or preset, or an
// off+preset contradiction, is a SANDBOX_UNAVAILABLE error and the command
// must not run. Backend binary/platform availability is enforced in
// sandbox.Run immediately before execution, also fail-closed.
func resolveBashSandboxConfig(profileCfg sandbox.Config) (sandbox.Config, error) {
	if err := config.CheckGlobalSettings(); err != nil {
		return sandbox.Config{}, err
	}
	modeRaw := os.Getenv("REFLECT_SANDBOX")
	presetRaw := os.Getenv("REFLECT_SANDBOX_PRESET")
	settings := config.LoadSettings()
	if settings.Sandbox != "" {
		modeRaw = settings.Sandbox
	}
	if settings.SandboxPreset != "" {
		presetRaw = settings.SandboxPreset
	}
	cfg, err := sandbox.ParseSandboxSetting(modeRaw, presetRaw)
	if err != nil {
		return sandbox.Config{}, err
	}
	cfg.Image = os.Getenv("REFLECT_SANDBOX_IMAGE")
	if !sandbox.Enabled(cfg) && (profileCfg.Mode != "" || profileCfg.Preset != "") {
		resolved, resolveErr := sandbox.ResolveConfig(profileCfg)
		if resolveErr != nil {
			return sandbox.Config{}, resolveErr
		}
		if resolved.Image == "" {
			resolved.Image = cfg.Image
		}
		cfg = resolved
	}
	if cfg.Image == "" {
		cfg.Image = sandbox.DefaultImage
	}
	return cfg, nil
}

// resolveBashSandboxConfigCtx layers per-session ToolContext.Sandbox onto
// resolveBashSandboxConfig when host env/settings did not already enable a sandbox.
func resolveBashSandboxConfigCtx(ctx context.Context, profileCfg sandbox.Config) (sandbox.Config, error) {
	cfg, err := resolveBashSandboxConfig(profileCfg)
	if err != nil {
		return sandbox.Config{}, err
	}
	tc := GetToolContext(ctx)
	if tc == nil || tc.Sandbox == nil || !sandbox.Enabled(*tc.Sandbox) {
		return cfg, nil
	}
	if sandbox.Enabled(cfg) {
		return cfg, nil
	}
	resolved, err := sandbox.ResolveConfig(*tc.Sandbox)
	if err != nil {
		return sandbox.Config{}, err
	}
	if resolved.Image == "" {
		resolved.Image = cfg.Image
	}
	if resolved.Image == "" {
		resolved.Image = sandbox.DefaultImage
	}
	return resolved, nil
}

// bashEscalationApprover adapts the session permission check to the sandbox
// escalation hook. The check is the engine's existing approval seam
// (PermissionService via EvaluateTool), so sandbox widening rides whatever
// tiers/prompts the permission layer currently provides — it derives no
// authority of its own. Nil (no check wired) means no retry.
func bashEscalationApprover(ctx context.Context, command string) sandbox.Approver {
	tc := GetToolContext(ctx)
	if tc == nil || tc.PermissionCheck == nil {
		return nil
	}
	check := tc.PermissionCheck
	return func(approveCtx context.Context, offer sandbox.Escalation) (bool, error) {
		granted, msg := check(approveCtx, "Bash", map[string]interface{}{
			"command":                command,
			"sandbox_preset":         string(offer.From),
			"sandbox_escalation_to":  string(offer.To),
			"sandbox_escalation_for": offer.Reason,
		})
		if !granted {
			if strings.TrimSpace(msg) != "" {
				return false, fmt.Errorf("%s", msg)
			}
			return false, errors.New("sandbox escalation denied by permission check")
		}
		return true, nil
	}
}

func bashSandboxCommand(command string) string {
	return "bash -o pipefail -c '" + strings.ReplaceAll(command, "'", "'\\''") + "'"
}
