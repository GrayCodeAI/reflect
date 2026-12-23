package tool

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

// requireHostShell reports an error when commands have to run in a sandbox.
// Every tool except Bash calls it, because they start their shell on the host.
func requireHostShell(ctx context.Context) error {
	cfg, err := resolveBashSandboxConfigCtx(ctx, sandbox.Config{})
	if err != nil {
		return err
	}
	if sandbox.Enabled(cfg) {
		return errors.New("unavailable with the configured sandbox; run the command with Bash")
	}
	return nil
}

// validateShellCommand applies the full Bash safety stack to a shell command
// string. It is shared by BashTool and the persistent-terminal tools so that
// every path that hands a model-supplied string to a shell gets the same
// destructive-command, AST, and obfuscation checks.
//
// A nil error means the command passed the static safety layer. It does not
// imply the command is safe to run without a permission prompt.
func validateShellCommand(ctx context.Context, command string) error {
	if command == "" {
		return fmt.Errorf("command is required")
	}

	// Explore/plan hard gate: segment-aware read-only allowlist (PACK-02).
	if tc := GetToolContext(ctx); tc != nil && tc.ReadOnlyBash {
		if err := ExploreBashAllowed(command); err != nil {
			return fmt.Errorf("blocked (explore/plan read-only bash): %w", err)
		}
	}

	// Safety layer: block destructive commands before any execution.
	if IsDestructiveCommand(command) {
		return fmt.Errorf("blocked: destructive command pattern detected — %s", command)
	}

	// AST safety layer: walk the bash AST looking for nested dangers
	// (substitution bodies containing destructive commands, heredoc
	// bodies with eval/exec, process substitutions). This is the
	// second-pass safety check that catches what the regex layer
	// misses — for example, the regex layer flags `echo $(rm -rf /)`
	// because the outer string contains "rm -rf", but it does NOT flag
	// the safer-looking `echo $(date +%Y)`. The AST layer is the one
	// that actually checks the INNER content. The findings are
	// surfaced as a hard-block error so a future sub-agent turn cannot
	// build on top of a command that contains a nested destructive
	// command.
	if err := destructiveInside(command); err != nil {
		return err
	}

	// Normalize command to prevent trivial bypass of dangerous-command detection.
	normalized := normalizeCommand(command)

	// Hard block: always-dangerous patterns
	if containsDangerous(normalized) {
		return fmt.Errorf("blocked: dangerous command pattern detected")
	}

	if err := checkApproval(ctx, command); err != nil {
		return err
	}
	// Not even an approval opens a file with credentials.
	if reason := CommandReferencesSensitivePath(command); reason != "" {
		return fmt.Errorf("blocked: %s", reason)
	}

	// Block zsh zmodload which enables dangerous modules
	if zmodloadRe.MatchString(command) {
		return fmt.Errorf("blocked: zmodload can enable dangerous zsh modules")
	}

	// Block IFS injection
	if ifsInjectionRe.MatchString(command) {
		return fmt.Errorf("blocked: IFS variable usage bypasses security validation")
	}

	// Block carriage return
	if strings.Contains(command, "\r") {
		return fmt.Errorf("blocked: carriage return can cause shell-quote/bash tokenization differential")
	}

	// Block /proc/*/environ access
	if procEnvironRe.MatchString(command) {
		return fmt.Errorf("blocked: /proc/*/environ access can expose environment variables")
	}
	if hasBlockedEnvironmentDump(command) {
		return fmt.Errorf("blocked: dumping environment variables can expose API keys")
	}
	if reflectEnvReadRe.MatchString(command) {
		return fmt.Errorf("blocked: reading ~/.reflect env files can expose API keys")
	}
	if apiKeyEchoRe.MatchString(command) {
		return fmt.Errorf("blocked: echoing API key environment variables is not allowed")
	}

	// Block ANSI-C quoting, except for tabs and line breaks
	if ansiCQuotingRe.MatchString(quotedWhitespaceRe.ReplaceAllString(command, "")) {
		return fmt.Errorf("blocked: ANSI-C quoting can hide dangerous characters")
	}

	// Block empty quote pairs before dash
	if emptyQuotePairRe.MatchString(command) {
		return fmt.Errorf("blocked: empty quote pair before dash can hide flags")
	}

	// Block consecutive quotes. The usual way to write a single quote inside
	// a string in single quotes hides nothing.
	if consecutiveQuotesExecRe.MatchString(strings.ReplaceAll(command, `'"'"'`, "")) {
		return fmt.Errorf("blocked: consecutive quotes indicate obfuscation attempt")
	}

	return nil
}

// A named Go diagnostic is not an environment dump. Keep the exception
// literal and segment-local so a second command or expansion cannot use it
// to bypass the environment protection. Proxy and authentication settings
// are deliberately excluded because their values can contain credentials.
func hasBlockedEnvironmentDump(command string) bool {
	for _, segment := range splitShellSegments(command) {
		if envDumpRe.MatchString(segment) && !isNamedGoDiagnostic(segment) && !usesNameEnv(segment) {
			return true
		}
	}
	return false
}

// showsEnvRe finds what may show the environment of a started program.
var showsEnvRe = regexp.MustCompile(`(?i)\b(?:env|environ|printenv|set|export|declare|typeset|compgen)\b`)

// usesNameEnv reports whether a command that has the word env shows nothing of
// the environment: it sets variables for another program, or env is the name
// of a folder.
func usesNameEnv(command string) bool {
	if strings.ContainsAny(command, "$`\\()") {
		return false
	}
	args := tokenizeShellWords(command)
	if len(args) < 2 {
		return false
	}
	switch commandBase(args[0]) {
	case "env":
		args = args[1:]
		for len(args) > 0 && envAssignmentRe.MatchString(args[0]) {
			args = args[1:]
		}
		return len(args) > 0 && !strings.HasPrefix(args[0], "-") &&
			!showsEnvRe.MatchString(strings.Join(args, " "))
	case "cd", "ls", "mkdir", "rm", "virtualenv":
		return true
	case "python", "python3":
		return len(args) > 3 && args[1] == "-m" && args[2] == "venv"
	}
	return false
}

var envAssignmentRe = regexp.MustCompile(`^\w+=`)

func isNamedGoDiagnostic(command string) bool {
	if strings.ContainsAny(command, "$`\\()<>") {
		return false
	}
	args := tokenizeShellWords(command)
	if len(args) < 3 || commandBase(args[0]) != "go" || args[1] != "env" {
		return false
	}
	args = args[2:]
	if args[0] == "-json" {
		args = args[1:]
	}
	if len(args) == 0 {
		return false
	}
	for _, name := range args {
		switch name {
		case "GOTOOLCHAIN", "GOFLAGS", "GOROOT", "GOPATH", "GOMOD", "GOWORK", "GOVERSION",
			"GOOS", "GOARCH", "GOHOSTOS", "GOHOSTARCH", "GOCACHE", "GOMODCACHE", "GOBIN", "CGO_ENABLED":
		default:
			return false
		}
	}
	return true
}

// validateTerminalInput applies the destructive-command subset of the shell
// safety stack to input sent to a persistent terminal. It deliberately omits
// the interactive-hostile checks (carriage return, quote obfuscation) that
// would break raw keystroke input, while still blocking destructive commands,
// nested AST dangers, and hard-deny patterns.
func validateTerminalInput(ctx context.Context, input string) error {
	if strings.TrimSpace(input) == "" {
		return nil
	}
	if IsDestructiveCommand(input) {
		return fmt.Errorf("blocked: destructive command pattern detected — %s", input)
	}
	if err := destructiveInside(input); err != nil {
		return err
	}
	if containsDangerous(normalizeCommand(input)) {
		return fmt.Errorf("blocked: dangerous command pattern detected")
	}
	if err := checkApproval(ctx, input); err != nil {
		return err
	}
	if reason := CommandReferencesSensitivePath(input); reason != "" {
		return fmt.Errorf("blocked: %s", reason)
	}
	return nil
}

// destructiveInside finds a destructive command inside a substitution, where
// the checks of the whole text may miss it.
func destructiveInside(command string) error {
	var found []string
	for _, f := range bashASTAnalyze(command) {
		if f.destructive {
			found = append(found, f.String())
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("blocked: AST safety layer flagged %d finding(s): %s", len(found), strings.Join(found, "; "))
}

func containsDangerous(command string) bool {
	lower := strings.ToLower(command)
	return slices.ContainsFunc(dangerousSubstrings, func(pat string) bool { return strings.Contains(lower, pat) }) &&
		ExploreBashAllowed(command) != nil
}
