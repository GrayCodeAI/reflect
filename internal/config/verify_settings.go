package config

import (
	"time"

	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// VerifyLoopConfig maps the settings fields for bounded post-edit
// verification (auto_lint / auto_test + caps + explicit commands) onto the
// verifyloop cycle config. Unset/false means disabled: nothing runs after
// edits. Verifyloop.Normalized (applied by the consumer) supplies the
// defaults for zero caps and clamps them to hard ceilings.
func (s Settings) VerifyLoopConfig() verifyloop.Config {
	cfg := verifyloop.Config{
		LintCommand:       append([]string(nil), s.LintCommand...),
		TestCommand:       append([]string(nil), s.TestCommand...),
		MaxRounds:         s.AutoLintTestMaxRounds,
		MaxFeedbackTokens: s.AutoLintTestMaxFeedbackTokens,
	}
	if s.AutoLint != nil {
		cfg.AutoLint = *s.AutoLint
	}
	if s.AutoTest != nil {
		cfg.AutoTest = *s.AutoTest
	}
	if s.AutoLintTestMaxWallSeconds > 0 {
		cfg.MaxWallClock = time.Duration(s.AutoLintTestMaxWallSeconds) * time.Second
	}
	return cfg
}
