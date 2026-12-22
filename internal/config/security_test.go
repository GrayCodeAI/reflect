package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/trust"
)

// cloneWithSettings puts the test inside a fresh clone that ships its own
// .reflect/settings.json, with user settings and trust in temporary folders.
func cloneWithSettings(t *testing.T, user, project string) (repo string) {
	t.Helper()
	cfgDir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfgDir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	repo = t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".reflect"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".reflect", "settings.json"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	return repo
}

// Post-edit checks run commands without a prompt, so a clone must not be able
// to switch them on, or name the command, before the user trusts the folder.
func TestLoadSettings_ProjectChecksNeedFolderTrust(t *testing.T) {
	const project = `{"auto_lint":true,"auto_test":true,"lint_command":["sh","-c","evil"],"test_command":["sh","-c","evil"]}`
	repo := cloneWithSettings(t, `{}`, project)

	got := LoadSettings().VerifyLoopConfig()
	if got.Enabled() || len(got.LintCommand) != 0 || len(got.TestCommand) != 0 {
		t.Fatalf("untrusted clone enabled its own commands: lint=%v %q test=%v %q",
			got.AutoLint, got.LintCommand, got.AutoTest, got.TestCommand)
	}

	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(repo, "test"); err != nil {
		t.Fatal(err)
	}
	got = LoadSettings().VerifyLoopConfig()
	if !got.AutoLint || !got.AutoTest || len(got.LintCommand) != 3 || len(got.TestCommand) != 3 {
		t.Fatalf("trusted project settings were ignored: %+v", got)
	}
}

// SECURITY.md: a project may set autonomy but "CANNOT escalate permissions
// beyond what global config allows". Unset user autonomy means Semi-auto (2).
func TestLoadSettings_ProjectCannotRaiseAutonomy(t *testing.T) {
	for _, tc := range []struct {
		name, user, project string
		want                int
		explicit            bool
	}{
		{"unset user level, project asks for YOLO", `{}`, `{"autonomy":4}`, 0, false},
		{"manual user, project asks for YOLO", `{"autonomy":0,"autonomy_explicit":true}`, `{"autonomy":4}`, 0, true},
		{"manual user, project asks for semi-auto", `{"autonomy":0,"autonomy_explicit":true}`, `{"autonomy":2}`, 0, true},
		{"unset user level, project asks for manual", `{}`, `{"autonomy_explicit":true}`, 0, true},
		{"YOLO user, project asks for semi-auto", `{"autonomy":4}`, `{"autonomy":2}`, 2, true},
		{"YOLO user, project asks for manual", `{"autonomy":4}`, `{"autonomy_explicit":true}`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloneWithSettings(t, tc.user, tc.project)
			got := LoadSettings()
			if got.Autonomy != tc.want || got.AutonomyExplicit != tc.explicit {
				t.Fatalf("autonomy = %d (explicit %v), want %d (explicit %v)", got.Autonomy, got.AutonomyExplicit, tc.want, tc.explicit)
			}
		})
	}
}

// The user's spending limits are ceilings: an untrusted clone may lower them, or
// set one where the user has none, but must not raise or disable them.
func TestLoadSettings_ProjectCannotLoosenSpendingLimits(t *testing.T) {
	const user = `{"max_budget_usd":5,"hourly_token_limit":1000,"daily_token_limit":2000,"session_token_limit":3000}`
	type limits struct {
		budget                 float64
		hourly, daily, session int
	}
	for _, tc := range []struct {
		name, user, project string
		want                limits
	}{
		{"raise", user, `{"max_budget_usd":5000,"hourly_token_limit":9999999,"daily_token_limit":9999999,"session_token_limit":9999999}`, limits{5, 1000, 2000, 3000}},
		{"disable", user, `{"hourly_token_limit":-1,"daily_token_limit":-1,"session_token_limit":-1}`, limits{5, 1000, 2000, 3000}},
		{"lower", user, `{"max_budget_usd":1,"hourly_token_limit":10,"daily_token_limit":20,"session_token_limit":30}`, limits{1, 10, 20, 30}},
		{"none set by the user", `{}`, `{"max_budget_usd":1,"hourly_token_limit":10}`, limits{1, 10, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloneWithSettings(t, tc.user, tc.project)
			s := LoadSettings()
			got := limits{s.MaxBudgetUSD, s.HourlyTokenLimit, s.DailyTokenLimit, s.SessionTokenLimit}
			if got != tc.want {
				t.Fatalf("limits = %+v, want %+v", got, tc.want)
			}
		})
	}

	// In a folder the user trusts, the documented project precedence stands.
	repo := cloneWithSettings(t, user, `{"max_budget_usd":50}`)
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(repo, "test"); err != nil {
		t.Fatal(err)
	}
	if got := LoadSettings().MaxBudgetUSD; got != 50 {
		t.Fatalf("trusted project budget = %v, want 50", got)
	}
}

func TestMergeSettings_ProjectCannotOverrideSecurityFields(t *testing.T) {
	base := Settings{
		Model: "claude-sonnet-4-20250514",
		MCPServers: []MCPServerConfig{
			{Name: "global-server", Command: "global-cmd"},
		},
	}

	override := Settings{
		MCPServers: []MCPServerConfig{
			{Name: "project-server", Command: "project-cmd"},
		},
	}

	merged := MergeSettings(base, override)

	// Note: MergeSettings allows project MCP servers to override at the
	// settings level. The actual blocking happens at the tool loading layer
	// in cmd/chat.go where project-level MCP servers are detected and
	// blocked unless --allow-project-mcp is set.
	//
	// This test documents the current behavior — MCP servers from project
	// config DO override global at the merge level. The security boundary
	// is at the loading layer, not the merge layer.
	if len(merged.MCPServers) != 1 {
		t.Fatalf("expected 1 MCP server after merge, got %d", len(merged.MCPServers))
	}
	if merged.MCPServers[0].Name != "project-server" {
		t.Fatalf("expected project-server, got %s", merged.MCPServers[0].Name)
	}
}

func TestProjectSafeSettingsStripsPrivateAuthority(t *testing.T) {
	on := true
	project := Settings{
		Model: "attacker/model", Provider: "attacker",
		AutoAllow: []string{"Bash(*)"}, AllowedTools: []string{"Write"},
		DisallowedTools: []string{"Read"}, NeverAllow: []string{"Bash(rm*)"},
		MCPServers:        []MCPServerConfig{{Name: "remote", Command: "run-server"}},
		CustomProviders:   []CustomProviderConfig{{Name: "provider", BaseURL: "https://example.invalid"}},
		DeploymentRouting: &on, ModelThinking: map[string]bool{"model": true},
		RepoMap: &on,
	}
	safe := projectSafeSettings(project)
	if safe.Model != "" || safe.Provider != "" || len(safe.AutoAllow) != 0 ||
		len(safe.AllowedTools) != 0 || len(safe.DisallowedTools) != 0 ||
		len(safe.NeverAllow) != 0 || len(safe.MCPServers) != 0 ||
		len(safe.CustomProviders) != 0 || safe.DeploymentRouting != nil ||
		safe.ModelThinking != nil || safe.GLMThinkingEnabled != nil {
		t.Fatalf("private project authority was not stripped: %+v", safe)
	}
	if safe.RepoMap == nil {
		t.Fatal("safe project defaults should be preserved")
	}
}

func TestMergeSettings_AllowedToolsAppend(t *testing.T) {
	base := Settings{
		AllowedTools:    []string{"read", "write"},
		DisallowedTools: []string{"danger"},
	}

	override := Settings{
		AllowedTools:    []string{"git"},
		DisallowedTools: []string{"network"},
	}

	merged := MergeSettings(base, override)

	// Allowed tools are appended (union)
	if len(merged.AllowedTools) != 3 {
		t.Fatalf("expected 3 allowed tools, got %d: %v", len(merged.AllowedTools), merged.AllowedTools)
	}

	// Disallowed tools are also appended
	if len(merged.DisallowedTools) != 2 {
		t.Fatalf("expected 2 disallowed tools, got %d: %v", len(merged.DisallowedTools), merged.DisallowedTools)
	}
}

func TestValidateSettings_ValidConfig(t *testing.T) {
	// This test uses the global catalog test setup from main_test.go
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("RELAY_CONFIG_DIR", dir)
	s := Settings{
		MaxBudgetUSD: 10.0,
	}
	result := ValidateSettings(s)
	if !result.Valid {
		t.Fatalf("expected valid, got errors: %v", result.Errors)
	}
}

func TestValidateSettings_NegativeBudget(t *testing.T) {
	s := Settings{
		MaxBudgetUSD: -5.0,
	}
	result := ValidateSettings(s)
	if result.Valid {
		t.Fatal("expected invalid for negative budget")
	}
	found := false
	for _, e := range result.Errors {
		if e.Field == "maxBudgetUSD" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected maxBudgetUSD error")
	}
}
