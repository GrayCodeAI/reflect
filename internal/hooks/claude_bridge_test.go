package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/trust"
)

func TestParseAndMergeBridgeHooks_ClaudeAndCodexDialects(t *testing.T) {
	claudeJSON := `{
		"hooks": {
			"PreToolUse": [
				{
					"matcher": "Read|Write",
					"hooks": [
						{"type": "command", "command": "echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"allow\",\"additionalContext\":\"ctx1\"}}'"},
						{"type": "prompt", "command": "ignored-non-command"}
					]
				}
			],
			"Stop": [
				{
					"matcher": "ignored-on-stop",
					"hooks": [{"type": "command", "command": "echo done"}]
				}
			]
		}
	}`
	cfg, err := ParseBridgeHookConfig([]byte(claudeJSON), DialectClaudeCode, BridgeSubstitutionVars{
		ProjectDir: "/tmp/proj",
	})
	if err != nil {
		t.Fatalf("ParseBridgeHookConfig failed: %v", err)
	}
	if len(cfg.Skipped) != 1 || cfg.Skipped[0] != "PreToolUse:prompt" {
		t.Fatalf("expected skipped PreToolUse:prompt, got %+v", cfg.Skipped)
	}
	if !MatchesHookMatcher("Read|Write", "Write", DialectClaudeCode) || MatchesHookMatcher("Read|Write", "Bash", DialectClaudeCode) {
		t.Fatal("Claude literal matcher mismatch")
	}

	// Codex regex invalid syntax fails loud at load.
	if _, err := ParseBridgeHookConfig([]byte(`{"hooks":{"PreToolUse":[{"matcher":"[invalid","hooks":[{"type":"command","command":"true"}]}]}}`), DialectCodex, BridgeSubstitutionVars{}); err == nil {
		t.Fatal("expected invalid regex error on Codex matcher")
	}

	// Outcome precedence merge: deny > ask > allow
	oAllow := ParseBridgeHookOutput(0, true, `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","additionalContext":"allowed note"}}`, "", "PreToolUse")
	oAsk := ParseBridgeHookOutput(0, true, `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"confirm?"}}`, "", "PreToolUse")
	oExit2 := ParseBridgeHookOutput(2, true, "", "blocked by exit 2 rule", "PreToolUse")
	merged := MergeBridgeHookOutcomes([]BridgeHookOutput{oAllow, oAsk, oExit2})
	if merged.Decision != "deny" || merged.Reason != "blocked by exit 2 rule" || len(merged.AdditionalContext) != 1 {
		t.Fatalf("unexpected merged outcome: %+v", merged)
	}
}

func TestHookBridgeSet_ExecuteRealShellCommand(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "check.sh")
	_ = os.WriteFile(script, []byte("#!/bin/sh\necho '{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"deny\",\"permissionDecisionReason\":\"policy rejected\"}}'\n"), 0o755)

	cfg, err := ParseBridgeHookConfig([]byte(`{
		"PreToolUse": [{
			"matcher": "Bash",
			"hooks": [{"type": "command", "command": "`+script+`", "timeout": 10}]
		}]
	}`), DialectClaudeCode, BridgeSubstitutionVars{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	set := &HookBridgeSet{ProjectDir: dir}
	set.AddConfig(cfg)

	out := set.Run(context.Background(), "PreToolUse", "Bash", map[string]any{
		"tool_name":  "Bash",
		"tool_input": json.RawMessage(`{"command":"rm -rf"}`),
	})
	if out.Decision != "deny" || !strings.Contains(out.Reason, "policy rejected") {
		t.Fatalf("expected deny from live command hook, got %+v", out)
	}
}

// A cloned repository can commit any of these files. None may contribute a
// hook command until the user trusts the folder, and all must work afterwards.
func TestLoadHookBridgeSet_ProjectHooksNeedFolderTrust(t *testing.T) {
	const hookJSON = `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`
	for _, rel := range []string{
		".reflect/hooks.json",
		".claude/settings.json",
		".claude/settings.local.json",
		".claude/hooks.json",
		".codex/hooks.json",
	} {
		t.Run(rel, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
			t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
			repo := t.TempDir()
			path := filepath.Join(repo, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(hookJSON), 0o600); err != nil {
				t.Fatal(err)
			}

			if LoadHookBridgeSet(repo).HasHooks("PreToolUse") {
				t.Fatalf("%s from an untrusted repository was loaded", rel)
			}

			store, err := trust.Open("")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Trust(repo, "test"); err != nil {
				t.Fatal(err)
			}
			if !LoadHookBridgeSet(repo).HasHooks("PreToolUse") {
				t.Fatalf("%s from a trusted repository was not loaded", rel)
			}
		})
	}
}
