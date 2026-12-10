package cmd

import (
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
)

// P1-11 unification: an explicit usage_limits.max_cost_usd wins; otherwise
// the resolved legacy budget (flag over settings.max_budget_usd) feeds the
// same engine cap. Zero config stays unlimited.
func TestUsageLimitsFromSettingsUnification(t *testing.T) {
	// No section, no budget: unlimited.
	if limits := usageLimitsFromSettings(reflectconfig.Settings{}, 0); !limits.IsZero() {
		t.Fatalf("zero config must be unlimited, got %+v", limits)
	}
	// Legacy budget only: unified into the engine cost cap.
	limits := usageLimitsFromSettings(reflectconfig.Settings{MaxBudgetUSD: 7}, 7)
	if limits.MaxCostUSD != 7 || !limits.HardEnabled() {
		t.Fatalf("legacy budget unification = %+v, want MaxCostUSD 7", limits)
	}
	// Flag-resolved budget (12) wins over settings.max_budget_usd (7) when
	// the section does not set its own cap.
	limits = usageLimitsFromSettings(reflectconfig.Settings{MaxBudgetUSD: 7}, 12)
	if limits.MaxCostUSD != 12 {
		t.Fatalf("effective budget must win, got %.2f", limits.MaxCostUSD)
	}
	// Explicit section cap wins over both.
	s := reflectconfig.Settings{
		MaxBudgetUSD: 7,
		UsageLimits: &reflectconfig.UsageLimitsConfig{
			MaxSteps: 25, TokenBudget: 1000, WallClockSeconds: 90, MaxCostUSD: 3,
			ProjectTokenQuota: 5000, AgentTokenQuota: 500, QuotaWindowSeconds: 3600,
		},
	}
	limits = usageLimitsFromSettings(s, 12)
	if limits.MaxCostUSD != 3 || limits.MaxSteps != 25 || limits.TokenBudget != 1000 ||
		limits.WallClock != 90*time.Second || limits.ProjectTokenQuota != 5000 || limits.AgentTokenQuota != 500 ||
		limits.QuotaWindow != time.Hour {
		t.Fatalf("section mapping = %+v", limits)
	}
	// A window alone (no quota axes) stays fully zero-config.
	onlyWindow := reflectconfig.Settings{UsageLimits: &reflectconfig.UsageLimitsConfig{QuotaWindowSeconds: 3600}}
	if limits := usageLimitsFromSettings(onlyWindow, 0); !limits.IsZero() {
		t.Fatalf("window-only settings must stay unlimited (IsZero), got %+v", limits)
	}
}

func TestApplyUsageLimitsToMissionConfig(t *testing.T) {
	var cfg mission.Config
	applyUsageLimitsToMissionConfig(&cfg, reflectconfig.Settings{})
	if cfg.PerWorkerMaxSteps != 0 || cfg.PerWorkerTokenBudget != 0 || cfg.PerWorkerTimeout != 0 {
		t.Fatalf("zero settings must leave mission config untouched: %+v", cfg)
	}
	applyUsageLimitsToMissionConfig(&cfg, reflectconfig.Settings{
		UsageLimits: &reflectconfig.UsageLimitsConfig{
			MaxSteps: 9, TokenBudget: 4000, WallClockSeconds: 120,
		},
	})
	if cfg.PerWorkerMaxSteps != 9 || cfg.PerWorkerTokenBudget != 4000 || cfg.PerWorkerTimeout != 2*time.Minute {
		t.Fatalf("mission config = steps %d tokens %d timeout %s, want 9/4000/2m0s",
			cfg.PerWorkerMaxSteps, cfg.PerWorkerTokenBudget, cfg.PerWorkerTimeout)
	}
	// Legacy max_turns alias feeds per-worker steps.
	var cfg2 mission.Config
	applyUsageLimitsToMissionConfig(&cfg2, reflectconfig.Settings{
		UsageLimits: &reflectconfig.UsageLimitsConfig{MaxTurns: 4},
	})
	if cfg2.PerWorkerMaxSteps != 4 {
		t.Fatalf("max_turns alias = %d, want 4", cfg2.PerWorkerMaxSteps)
	}
}
