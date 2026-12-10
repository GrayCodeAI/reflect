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
	if cfg.PerWorkerMaxSteps != 0 || cfg.PerWorkerTokenBudget != 0 || cfg.PerWorkerTimeout != 0 ||
		cfg.PerWorkerProjectTokenQuota != 0 || cfg.PerWorkerProjectCostQuotaUSD != 0 ||
		cfg.PerWorkerAgentTokenQuota != 0 || cfg.PerWorkerAgentCostQuotaUSD != 0 || cfg.PerWorkerQuotaWindow != 0 {
		t.Fatalf("zero settings must leave mission config untouched: %+v", cfg)
	}
	applyUsageLimitsToMissionConfig(&cfg, reflectconfig.Settings{
		UsageLimits: &reflectconfig.UsageLimitsConfig{
			MaxSteps: 9, TokenBudget: 4000, WallClockSeconds: 120,
			ProjectTokenQuota: 5000, ProjectCostQuotaUSD: 2.5,
			AgentTokenQuota: 600, AgentCostQuotaUSD: 0.75,
			QuotaWindowSeconds: 3600,
		},
	})
	if cfg.PerWorkerMaxSteps != 9 || cfg.PerWorkerTokenBudget != 4000 || cfg.PerWorkerTimeout != 2*time.Minute {
		t.Fatalf("mission config = steps %d tokens %d timeout %s, want 9/4000/2m0s",
			cfg.PerWorkerMaxSteps, cfg.PerWorkerTokenBudget, cfg.PerWorkerTimeout)
	}
	if cfg.PerWorkerProjectTokenQuota != 5000 || cfg.PerWorkerProjectCostQuotaUSD != 2.5 ||
		cfg.PerWorkerAgentTokenQuota != 600 || cfg.PerWorkerAgentCostQuotaUSD != 0.75 ||
		cfg.PerWorkerQuotaWindow != time.Hour {
		t.Fatalf("mission quota config = project %d/$%.2f agent %d/$%.2f window %s, want 5000/$2.50 600/$0.75 1h0m0s",
			cfg.PerWorkerProjectTokenQuota, cfg.PerWorkerProjectCostQuotaUSD,
			cfg.PerWorkerAgentTokenQuota, cfg.PerWorkerAgentCostQuotaUSD, cfg.PerWorkerQuotaWindow)
	}
	// The mapping does not stamp the canonical quota key/path: the
	// multiagent layer derives the key from RepoDir per worker.
	if cfg.QuotaProjectKey != "" || cfg.QuotaPath != "" {
		t.Fatalf("mapping must leave QuotaProjectKey/QuotaPath empty, got %q/%q", cfg.QuotaProjectKey, cfg.QuotaPath)
	}
	// Legacy max_turns alias feeds per-worker steps.
	var cfg2 mission.Config
	applyUsageLimitsToMissionConfig(&cfg2, reflectconfig.Settings{
		UsageLimits: &reflectconfig.UsageLimitsConfig{MaxTurns: 4},
	})
	if cfg2.PerWorkerMaxSteps != 4 {
		t.Fatalf("max_turns alias = %d, want 4", cfg2.PerWorkerMaxSteps)
	}
	// A window alone maps the window but no quota axes (the engine
	// QuotaEnabled gate then installs nothing on worker sessions).
	var cfg3 mission.Config
	applyUsageLimitsToMissionConfig(&cfg3, reflectconfig.Settings{
		UsageLimits: &reflectconfig.UsageLimitsConfig{QuotaWindowSeconds: 600},
	})
	if cfg3.PerWorkerQuotaWindow != 10*time.Minute || cfg3.PerWorkerProjectTokenQuota != 0 || cfg3.PerWorkerAgentTokenQuota != 0 {
		t.Fatalf("window-only mapping = %+v, want window 10m with zero quota axes", cfg3)
	}
}
