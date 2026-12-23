package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// HookDialect identifies which hook configuration & wire dialect is in use.
type HookDialect string

const (
	DialectClaudeCode HookDialect = "claude-code"
	DialectCodex      HookDialect = "codex"

	defaultBridgeHookTimeout = 600 * time.Second
	bridgeBlockingExitCode   = 2
	maxBridgeStderrSummary   = 2048
)

var claudeLiteralPatternRe = regexp.MustCompile(`^[A-Za-z0-9_|]+$`)

// BridgeSubstitutionVars holds optional substitution roots for Claude configs.
type BridgeSubstitutionVars struct {
	PluginRoot string
	ProjectDir string
}

// BridgeCommandHook describes one shell command hook in a matcher group.
type BridgeCommandHook struct {
	Command    string        `json:"command"`
	Timeout    time.Duration `json:"timeout,omitempty"`
	Dialect    HookDialect   `json:"dialect"`
	SourceFile string        `json:"source_file,omitempty"`
}

// BridgeMatcherGroup selects hooks whose matcher accepts an event's subject.
type BridgeMatcherGroup struct {
	Matcher string
	Mode    HookDialect
	Hooks   []BridgeCommandHook
}

// BridgeHookConfig holds parsed runnable command groups keyed by canonical
// event name (SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, Stop,
// SubagentStart, SubagentStop).
type BridgeHookConfig struct {
	Events  map[string][]BridgeMatcherGroup
	Skipped []string
}

var supportedBridgeEvents = map[HookDialect][]string{
	DialectClaudeCode: {"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "SubagentStart", "SubagentStop"},
	DialectCodex:      {"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"},
}

// BridgeHookOutput represents one executed command hook's decoded outcome.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-hook-protocol.
type BridgeHookOutput struct {
	ExitCode          int            `json:"exit_code"`
	HasExitCode       bool           `json:"has_exit_code"`
	Stdout            string         `json:"stdout"`
	Stderr            string         `json:"stderr"`
	Continue          *bool          `json:"continue,omitempty"`
	StopReason        string         `json:"stop_reason,omitempty"`
	SystemMessage     string         `json:"system_message,omitempty"`
	Decision          string         `json:"decision,omitempty"` // "allow", "ask", "deny", "approve", "block"
	Reason            string         `json:"reason,omitempty"`
	HookEventName     string         `json:"hook_event_name,omitempty"`
	AdditionalContext string         `json:"additional_context,omitempty"`
	UpdatedInput      map[string]any `json:"updated_input,omitempty"`
}

// MergedHookOutcome folds all matching hooks by strict precedence:
// deny/block > ask > allow/approve > none.
type MergedHookOutcome struct {
	Decision          string         `json:"decision"` // "allow" | "ask" | "deny" | "none"
	Reason            string         `json:"reason,omitempty"`
	Stop              bool           `json:"stop"`
	StopReason        string         `json:"stop_reason,omitempty"`
	AdditionalContext []string       `json:"additional_context,omitempty"`
	SystemMessages    []string       `json:"system_messages,omitempty"`
	UpdatedInput      map[string]any `json:"updated_input,omitempty"`
}

// ParseBridgeHookConfig decodes a Claude Code (`settings.json` or `hooks.json`)
// or Codex (`hooks.json`) config JSON payload and validates matchers fail-loud.
func ParseBridgeHookConfig(raw []byte, dialect HookDialect, vars BridgeSubstitutionVars) (*BridgeHookConfig, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse %s hook config: %w", dialect, err)
	}
	hooksMap := top
	if nested, ok := top["hooks"].(map[string]any); ok {
		hooksMap = nested
	}
	out := &BridgeHookConfig{
		Events: make(map[string][]BridgeMatcherGroup),
	}
	allowed := supportedBridgeEvents[dialect]
	for _, evName := range allowed {
		rawList, ok := hooksMap[evName].([]any)
		if !ok {
			continue
		}
		var groups []BridgeMatcherGroup
		for _, item := range rawList {
			gm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rawHooks, ok := gm["hooks"].([]any)
			if !ok {
				continue
			}
			var cmds []BridgeCommandHook
			for _, h := range rawHooks {
				hm, ok := h.(map[string]any)
				if !ok {
					continue
				}
				kind, _ := hm["type"].(string)
				if kind == "" {
					kind = "command"
				}
				if kind != "command" {
					out.Skipped = append(out.Skipped, fmt.Sprintf("%s:%s", evName, kind))
					continue
				}
				if dialect == DialectCodex {
					if asyncVal, _ := hm["async"].(bool); asyncVal {
						out.Skipped = append(out.Skipped, fmt.Sprintf("%s:async", evName))
						continue
					}
				}
				cmdStr, ok := hm["command"].(string)
				if !ok || strings.TrimSpace(cmdStr) == "" {
					continue
				}
				if dialect == DialectClaudeCode {
					cmdStr = substituteClaudeVars(cmdStr, vars)
				}
				var timeout time.Duration
				if secs, ok := hm["timeout"].(float64); ok && secs > 0 {
					timeout = time.Duration(secs * float64(time.Second))
				}
				cmds = append(cmds, BridgeCommandHook{
					Command: cmdStr,
					Timeout: timeout,
					Dialect: dialect,
				})
			}
			if len(cmds) == 0 {
				continue
			}
			matcher, _ := gm["matcher"].(string)
			if evName == "UserPromptSubmit" || evName == "Stop" {
				matcher = ""
			}
			if err := ValidateHookMatcher(matcher, dialect); err != nil {
				return nil, fmt.Errorf("%s on event %q: %w", dialect, evName, err)
			}
			groups = append(groups, BridgeMatcherGroup{
				Matcher: matcher,
				Mode:    dialect,
				Hooks:   cmds,
			})
		}
		if len(groups) > 0 {
			out.Events[evName] = groups
		}
	}
	return out, nil
}

func substituteClaudeVars(cmd string, vars BridgeSubstitutionVars) string {
	out := cmd
	if vars.PluginRoot != "" {
		out = strings.ReplaceAll(out, "${CLAUDE_PLUGIN_ROOT}", vars.PluginRoot)
	}
	if vars.ProjectDir != "" {
		out = strings.ReplaceAll(out, "${CLAUDE_PROJECT_DIR}", vars.ProjectDir)
	}
	return out
}

// ValidateHookMatcher rejects invalid regex matchers fail-loud at config load.
func ValidateHookMatcher(matcher string, dialect HookDialect) error {
	if matcher == "" || matcher == "*" {
		return nil
	}
	if dialect == DialectClaudeCode && claudeLiteralPatternRe.MatchString(matcher) {
		return nil
	}
	if _, err := regexp.Compile(matcher); err != nil {
		return fmt.Errorf("invalid matcher regex %q: %w", matcher, err)
	}
	return nil
}

// MatchesHookMatcher tests whether matcher selects query under the dialect's rules.
func MatchesHookMatcher(matcher, query string, dialect HookDialect) bool {
	if matcher == "" || matcher == "*" {
		return true
	}
	if dialect == DialectClaudeCode && claudeLiteralPatternRe.MatchString(matcher) {
		for _, alt := range strings.Split(matcher, "|") {
			if alt == query {
				return true
			}
		}
		return false
	}
	re, err := regexp.Compile(matcher)
	if err != nil {
		return false
	}
	return re.MatchString(query)
}

// ParseBridgeHookOutput decodes exit code, stdout JSON, and stderr into a
// dialect-neutral BridgeHookOutput.
func ParseBridgeHookOutput(exitCode int, hasExitCode bool, stdout, stderr, expectedEventName string) BridgeHookOutput {
	trimmedErr := strings.TrimSpace(stderr)
	trimmedOut := strings.TrimSpace(stdout)
	out := BridgeHookOutput{
		ExitCode:    exitCode,
		HasExitCode: hasExitCode,
		Stdout:      trimmedOut,
		Stderr:      trimmedErr,
	}
	if hasExitCode && exitCode == bridgeBlockingExitCode {
		out.Decision = "block"
		if trimmedErr != "" {
			out.Reason = trimmedErr
		}
		return out
	}
	if hasExitCode && exitCode == 0 && strings.HasPrefix(trimmedOut, "{") {
		var parsed map[string]any
		if json.Unmarshal([]byte(trimmedOut), &parsed) == nil && parsed != nil {
			applyStructuredHookJSON(&out, parsed, expectedEventName)
		}
	}
	return out
}

func applyStructuredHookJSON(out *BridgeHookOutput, parsed map[string]any, expectedEvent string) {
	if b, ok := parsed["continue"].(bool); ok {
		out.Continue = &b
	}
	if s, ok := parsed["stopReason"].(string); ok {
		out.StopReason = s
	}
	if s, ok := parsed["systemMessage"].(string); ok {
		out.SystemMessage = s
	}
	if s, ok := parsed["decision"].(string); ok && (s == "approve" || s == "block") {
		out.Decision = s
	}
	if s, ok := parsed["reason"].(string); ok {
		out.Reason = s
	}
	hso, ok := parsed["hookSpecificOutput"].(map[string]any)
	if !ok {
		return
	}
	evName, _ := hso["hookEventName"].(string)
	out.HookEventName = evName
	// Only accept event-scoped fields if discriminator matches or no guard is set.
	if expectedEvent != "" && evName != expectedEvent {
		return
	}
	if pd, ok := hso["permissionDecision"].(string); ok && (pd == "allow" || pd == "deny" || pd == "ask") {
		out.Decision = pd
	}
	if pdr, ok := hso["permissionDecisionReason"].(string); ok && pdr != "" {
		out.Reason = pdr
	}
	if ac, ok := hso["additionalContext"].(string); ok && ac != "" {
		out.AdditionalContext = ac
	}
	if ui, ok := hso["updatedInput"].(map[string]any); ok {
		out.UpdatedInput = ui
	}
}

func hookDecisionRank(dec string) int {
	switch dec {
	case "deny", "block":
		return 3
	case "ask":
		return 2
	case "approve", "allow":
		return 1
	default:
		return 0
	}
}

func hookDecisionFromRank(rank int) string {
	switch rank {
	case 3:
		return "deny"
	case 2:
		return "ask"
	case 1:
		return "allow"
	default:
		return "none"
	}
}

// MergeBridgeHookOutcomes merges multiple hook outputs by DSH's strict precedence
// rules (`deny > ask > allow`, sticky `continue: false`, ordered context).
func MergeBridgeHookOutcomes(outputs []BridgeHookOutput) MergedHookOutcome {
	maxRank := 0
	reasonsByRank := make(map[int][]string)
	merged := MergedHookOutcome{Decision: "none"}

	for _, o := range outputs {
		r := hookDecisionRank(o.Decision)
		if r > maxRank {
			maxRank = r
		}
		if (r == 3 || r == 2) && o.Reason != "" {
			reasonsByRank[r] = append(reasonsByRank[r], o.Reason)
		}
		if o.Continue != nil && !*o.Continue && !merged.Stop {
			merged.Stop = true
			merged.StopReason = o.StopReason
		}
		if o.AdditionalContext != "" {
			merged.AdditionalContext = append(merged.AdditionalContext, o.AdditionalContext)
		}
		if o.SystemMessage != "" {
			merged.SystemMessages = append(merged.SystemMessages, o.SystemMessage)
		}
		if o.UpdatedInput != nil {
			merged.UpdatedInput = o.UpdatedInput
		}
	}
	merged.Decision = hookDecisionFromRank(maxRank)
	if reasons := reasonsByRank[maxRank]; len(reasons) > 0 {
		merged.Reason = strings.Join(reasons, "\n\n")
	}
	return merged
}

// BridgeHookFile pairs a discovered JSON config path with its dialect.
type BridgeHookFile struct {
	Path    string
	Dialect HookDialect
}

// DiscoverBridgeHookFiles returns trusted Claude Code and Codex JSON hook files
// for projectDir in evaluation order.
func DiscoverBridgeHookFiles(projectDir string) []BridgeHookFile {
	var candidates []BridgeHookFile
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(
			candidates,
			BridgeHookFile{Path: filepath.Join(home, ".claude", "settings.json"), Dialect: DialectClaudeCode},
			BridgeHookFile{Path: filepath.Join(home, ".codex", "hooks.json"), Dialect: DialectCodex},
		)
	}
	if cfgDir := storage.ConfigDir(); cfgDir != "" {
		candidates = append(candidates, BridgeHookFile{
			Path:    filepath.Join(cfgDir, "hooks.json"),
			Dialect: DialectClaudeCode,
		})
	}
	// These files run shell commands, so the project itself must be trusted.
	// AllowLoadPath is not enough: it only knows automation directories such as
	// .claude/hooks and lets any other path through.
	if strings.TrimSpace(projectDir) != "" && trust.AllowProjectAutomation(projectDir) == nil {
		candidates = append(
			candidates,
			BridgeHookFile{Path: filepath.Join(projectDir, ".reflect", "hooks.json"), Dialect: DialectClaudeCode},
			BridgeHookFile{Path: filepath.Join(projectDir, ".claude", "settings.json"), Dialect: DialectClaudeCode},
			BridgeHookFile{Path: filepath.Join(projectDir, ".claude", "settings.local.json"), Dialect: DialectClaudeCode},
			BridgeHookFile{Path: filepath.Join(projectDir, ".claude", "hooks.json"), Dialect: DialectClaudeCode},
			BridgeHookFile{Path: filepath.Join(projectDir, ".codex", "hooks.json"), Dialect: DialectCodex},
		)
	}

	var found []BridgeHookFile
	seen := make(map[string]bool)
	for _, c := range candidates {
		abs, err := filepath.Abs(c.Path)
		if err != nil {
			abs = filepath.Clean(c.Path)
		}
		if seen[abs] {
			continue
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			seen[abs] = true
			c.Path = abs
			found = append(found, c)
		}
	}
	return found
}

// HookBridgeSet holds all validated Claude/Codex hook groups for a session workspace.
type HookBridgeSet struct {
	ProjectDir string
	Entries    map[string][]BridgeMatcherGroup
	Skipped    []string
}

// LoadHookBridgeSet discovers and parses all trusted Claude/Codex hook configs
// for projectDir. Invalid regex or malformed files log a warning and are skipped.
func LoadHookBridgeSet(projectDir string) *HookBridgeSet {
	set := &HookBridgeSet{
		ProjectDir: projectDir,
		Entries:    make(map[string][]BridgeMatcherGroup),
	}
	for _, f := range DiscoverBridgeHookFiles(projectDir) {
		raw, err := os.ReadFile(f.Path)
		if err != nil {
			slog.Warn("hooks-bridge: read failed", "path", f.Path, "error", err)
			continue
		}
		parsed, err := ParseBridgeHookConfig(raw, f.Dialect, BridgeSubstitutionVars{
			PluginRoot: filepath.Dir(f.Path),
			ProjectDir: projectDir,
		})
		if err != nil {
			slog.Warn("hooks-bridge: parse failed", "path", f.Path, "dialect", f.Dialect, "error", err)
			continue
		}
		for ev, groups := range parsed.Events {
			for gi := range groups {
				for hi := range groups[gi].Hooks {
					groups[gi].Hooks[hi].SourceFile = f.Path
				}
			}
			set.Entries[ev] = append(set.Entries[ev], groups...)
		}
		set.Skipped = append(set.Skipped, parsed.Skipped...)
	}
	return set
}

// AddConfig merges a directly parsed HookConfig into set (useful in tests/profiles).
func (s *HookBridgeSet) AddConfig(cfg *BridgeHookConfig) {
	if s == nil || cfg == nil {
		return
	}
	if s.Entries == nil {
		s.Entries = make(map[string][]BridgeMatcherGroup)
	}
	for ev, groups := range cfg.Events {
		s.Entries[ev] = append(s.Entries[ev], groups...)
	}
}

// HasHooks reports whether any hook is configured for eventName.
func (s *HookBridgeSet) HasHooks(eventName string) bool {
	return s != nil && len(s.Entries[eventName]) > 0
}

// Run executes all matching command hooks for eventName + matcherQuery and merges outcomes.
func (s *HookBridgeSet) Run(ctx context.Context, eventName, matcherQuery string, payload map[string]any) MergedHookOutcome {
	if s == nil || len(s.Entries[eventName]) == 0 {
		return MergedHookOutcome{Decision: "none"}
	}
	groups := s.Entries[eventName]
	var outputs []BridgeHookOutput
	for _, grp := range groups {
		if !MatchesHookMatcher(grp.Matcher, matcherQuery, grp.Mode) {
			continue
		}
		for _, hook := range grp.Hooks {
			outputs = append(outputs, runBridgeCommand(ctx, hook, eventName, payload, s.ProjectDir))
		}
	}
	if len(outputs) == 0 {
		return MergedHookOutcome{Decision: "none"}
	}
	return MergeBridgeHookOutcomes(outputs)
}

func runBridgeCommand(ctx context.Context, hook BridgeCommandHook, eventName string, payload map[string]any, projectDir string) BridgeHookOutput {
	timeout := hook.Timeout
	if timeout <= 0 {
		timeout = defaultBridgeHookTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	wirePayload := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		wirePayload[k] = v
	}
	if _, exists := wirePayload["hook_event_name"]; !exists {
		wirePayload["hook_event_name"] = eventName
	}
	stdinBytes, _ := json.Marshal(wirePayload)
	if hook.Dialect == DialectClaudeCode {
		stdinBytes = append(stdinBytes, '\n')
	}

	cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", hook.Command) // #nosec G204 -- executes workspace-configured hook command after trust verification
	if projectDir != "" {
		cmd.Dir = projectDir
	}
	if hook.Dialect == DialectClaudeCode && projectDir != "" {
		cmd.Env = append(slices.Clone(os.Environ()), "CLAUDE_PROJECT_DIR="+projectDir)
	}
	cmd.Stdin = bytes.NewReader(stdinBytes)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := procgroup.Run(cmd)
	exitCode := 0
	hasCode := true
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			hasCode = false
			if stderrBuf.Len() == 0 {
				stderrBuf.WriteString(err.Error())
			}
		}
	}
	stderrStr := stderrBuf.String()
	if len(stderrStr) > maxBridgeStderrSummary {
		stderrStr = stderrStr[:maxBridgeStderrSummary]
	}
	return ParseBridgeHookOutput(exitCode, hasCode, stdoutBuf.String(), stderrStr, eventName)
}
