package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUsageLimitsSettingsJSONRoundTrip(t *testing.T) {
	raw := `{"usage_limits":{"max_steps":25,"max_requests":40,"token_budget":200000,"wall_clock_seconds":600,"max_tool_calls":80,"max_cost_usd":12.5,"project_token_quota":1000000,"agent_cost_quota_usd":3.5}}`
	var s Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	if s.UsageLimits == nil {
		t.Fatal("usage_limits section not parsed")
	}
	u := s.UsageLimits
	if u.MaxSteps != 25 || u.MaxRequests != 40 || u.TokenBudget != 200000 || u.WallClockSeconds != 600 || u.MaxToolCalls != 80 || u.MaxCostUSD != 12.5 || u.ProjectTokenQuota != 1000000 || u.AgentCostQuotaUSD != 3.5 {
		t.Fatalf("parsed usage limits = %+v", u)
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"usage_limits"`, `"max_steps"`, `"token_budget"`, `"wall_clock_seconds"`, `"project_token_quota"`} {
		if !strings.Contains(string(out), key) {
			t.Fatalf("marshalled settings missing %s: %s", key, out)
		}
	}
}

func TestMergeSettingsUsageLimits(t *testing.T) {
	base := Settings{UsageLimits: &UsageLimitsConfig{MaxSteps: 10, TokenBudget: 1000}}
	override := Settings{UsageLimits: &UsageLimitsConfig{TokenBudget: 2000, MaxToolCalls: 5}}
	merged := MergeSettings(base, override)
	if merged.UsageLimits == nil {
		t.Fatal("merged usage limits nil")
	}
	if merged.UsageLimits.MaxSteps != 10 {
		t.Fatalf("zero override field must not clear base max_steps, got %d", merged.UsageLimits.MaxSteps)
	}
	if merged.UsageLimits.TokenBudget != 2000 || merged.UsageLimits.MaxToolCalls != 5 {
		t.Fatalf("positive override fields must win: %+v", merged.UsageLimits)
	}
	// Base must not be mutated through the merged copy's pointer for
	// fields the merge replaces wholesale on later merges is not promised;
	// the value fields above are the contract.
}

func TestUsageLimitsSettingValueKeys(t *testing.T) {
	s := Settings{UsageLimits: &UsageLimitsConfig{MaxSteps: 25, MaxCostUSD: 4.5, WallClockSeconds: 300}}
	cases := map[string]string{
		"usage_limits.max_steps":          "25",
		"usage_limits.max_cost_usd":       "4.5",
		"usage_limits.wall_clock_seconds": "300",
		"usage_limits.token_budget":       "0",
	}
	for key, want := range cases {
		got, ok := SettingValue(s, key)
		if !ok || got != want {
			t.Fatalf("SettingValue(%q) = %q, %v; want %q, true", key, got, ok, want)
		}
	}
	// Zero-config (no section) reads as empty/unlimited, still supported.
	if got, ok := SettingValue(Settings{}, "usage_limits.max_steps"); !ok || got != "0" {
		t.Fatalf("zero-config max_steps = %q, %v; want 0, true", got, ok)
	}
}

func TestUsageLimitsValidatorRejectsNegatives(t *testing.T) {
	s := Settings{UsageLimits: &UsageLimitsConfig{MaxSteps: -1, MaxCostUSD: -2}}
	res := ValidateSettings(s)
	if res.Valid {
		t.Fatalf("negative usage limits must be invalid: %+v", res)
	}
	joined := res.Error()
	if !strings.Contains(joined, "usage_limits.max_steps") || !strings.Contains(joined, "usage_limits.max_cost_usd") {
		t.Fatalf("validation errors = %q", joined)
	}
	if res := ValidateSettings(Settings{UsageLimits: &UsageLimitsConfig{MaxSteps: 5}}); !res.Valid {
		t.Fatalf("positive usage limits must validate: %v", res)
	}
}

func TestProjectSettingsCannotLoosenUsageLimits(t *testing.T) {
	project := UsageLimitsConfig{MaxSteps: 9999}
	safe := projectSafeSettings(Settings{UsageLimits: &project})
	if safe.UsageLimits != nil {
		t.Fatalf("project-local settings must not carry usage_limits, got %+v", safe.UsageLimits)
	}
}
