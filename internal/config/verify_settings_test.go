package config

import (
	"testing"
	"time"
)

func TestVerifyLoopConfigDefaultsOff(t *testing.T) {
	cfg := Settings{}.VerifyLoopConfig()
	if cfg.AutoLint || cfg.AutoTest {
		t.Fatalf("defaults must be off: %+v", cfg)
	}
	n := cfg.Normalized()
	if n.MaxRounds != 3 || n.MaxWallClock != 5*time.Minute || n.MaxFeedbackTokens != 8000 {
		t.Fatalf("normalized defaults = %+v", n)
	}
}

func TestVerifyLoopConfigAndMerge(t *testing.T) {
	enabled := true
	base := Settings{}
	override := Settings{
		AutoLint:                      &enabled,
		AutoLintTestMaxRounds:         2,
		AutoLintTestMaxWallSeconds:    45,
		AutoLintTestMaxFeedbackTokens: 500,
		LintCommand:                   []string{"make", "lint"},
	}
	merged := MergeSettings(base, override)
	cfg := merged.VerifyLoopConfig()
	if !cfg.AutoLint || cfg.AutoTest {
		t.Fatalf("merged cfg lint/test = %v/%v, want true/false", cfg.AutoLint, cfg.AutoTest)
	}
	if cfg.MaxRounds != 2 || cfg.MaxWallClock != 45*time.Second || cfg.MaxFeedbackTokens != 500 {
		t.Fatalf("merged caps = %+v", cfg)
	}
	if len(cfg.LintCommand) != 2 || cfg.LintCommand[1] != "lint" {
		t.Fatalf("lint command = %v", cfg.LintCommand)
	}

	// Explicit false in override must stick (opt-out), and auto_test is
	// independent from auto_lint.
	off := false
	merged2 := MergeSettings(merged, Settings{AutoLint: &off, AutoTest: &enabled})
	cfg2 := merged2.VerifyLoopConfig()
	if cfg2.AutoLint || !cfg2.AutoTest {
		t.Fatalf("merged2 lint/test = %v/%v, want false/true", cfg2.AutoLint, cfg2.AutoTest)
	}
}

func TestVerifyLoopSettingValueAndSet(t *testing.T) {
	s := Settings{AutoLint: BoolPtr(true)}
	if v, ok := SettingValue(s, "auto_lint"); !ok || v != "true" {
		t.Fatalf("auto_lint value = %q,%v", v, ok)
	}
	if v, ok := SettingValue(Settings{}, "auto_test"); !ok || v != "false" {
		t.Fatalf("unset auto_test must read false (default-off), got %q,%v", v, ok)
	}
	if v, ok := SettingValue(Settings{AutoLintTestMaxRounds: 4}, "auto_lint_test_max_rounds"); !ok || v != "4" {
		t.Fatalf("max rounds value = %q,%v", v, ok)
	}
}
