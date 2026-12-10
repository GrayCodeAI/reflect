// Package validator provides config validation utilities.
package config

import (
	"context"
	"fmt"
	"strings"
)

// ValidationError represents a config validation error.
type ValidationError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	Value   string `json:"value,omitempty"`
}

func (e ValidationError) Error() string {
	if e.Value != "" {
		return fmt.Sprintf("%s: %s (got: %s)", e.Field, e.Message, e.Value)
	}
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

// ValidationResult contains all validation errors.
type ValidationResult struct {
	Errors []ValidationError `json:"errors"`
	Valid  bool              `json:"valid"`
}

// Error returns a formatted error string.
func (r ValidationResult) Error() string {
	if r.Valid {
		return ""
	}
	var parts []string
	for _, e := range r.Errors {
		parts = append(parts, e.Error())
	}
	return strings.Join(parts, "; ")
}

// ValidateSettings validates a Settings object.
func ValidateSettings(s Settings) ValidationResult {
	var errors []ValidationError

	// Provider names are delegated to Relay. Do not hardcode/validate here.

	// Validate model selection (stored in relay provider.json)
	activeModel := strings.TrimSpace(s.Model)
	if activeModel == "" {
		activeModel = ActiveModel(context.Background())
	}
	if activeModel != "" && strings.Contains(activeModel, " ") {
		errors = append(errors, ValidationError{
			Field:   "model",
			Message: "model name cannot contain spaces",
			Value:   activeModel,
		})
	}

	activeProvider := strings.TrimSpace(s.Provider)
	if activeProvider == "" {
		activeProvider = ActiveProvider(context.Background())
	}
	// Reflect: validate API key is in the OS secret store (not in settings)
	if activeProvider != "" {
		envKey := ProviderAPIKeyEnv(activeProvider)
		if envKey != "" && EnvKeyStatus(activeProvider) != "set" {
			errors = append(errors, ValidationError{
				Field:   "apiKey",
				Message: fmt.Sprintf("save your %s API key with /config (%s)", activeProvider, CredentialStoreName()),
			})
		}
	}

	// Validate max budget
	if s.MaxBudgetUSD < 0 {
		errors = append(errors, ValidationError{
			Field:   "maxBudgetUSD",
			Message: "cannot be negative",
			Value:   fmt.Sprintf("%f", s.MaxBudgetUSD),
		})
	}
	for _, lim := range []struct {
		field string
		value int
	}{
		{"hourlyTokenLimit", s.HourlyTokenLimit},
		{"dailyTokenLimit", s.DailyTokenLimit},
		{"sessionTokenLimit", s.SessionTokenLimit},
	} {
		if lim.value < -1 {
			errors = append(errors, ValidationError{
				Field:   lim.field,
				Message: "must be -1 (unlimited), 0 (default), or a positive token count",
				Value:   fmt.Sprintf("%d", lim.value),
			})
		}
	}
	// Per-MCP-server hardening fields.
	validApprovalCategories := map[string]bool{
		"": true, "untrusted": true, "read-only": true, "destructive": true,
		"network": true, "execute": true, "filesystem": true, "other": true,
	}
	for _, srv := range s.MCPServers {
		if srv.TimeoutSeconds < 0 || srv.TimeoutSeconds > 600 {
			errors = append(errors, ValidationError{
				Field:   "mcpServers.timeout_seconds",
				Message: fmt.Sprintf("MCP server %q timeout_seconds must be 0 (default) to 600", srv.Name),
				Value:   fmt.Sprintf("%d", srv.TimeoutSeconds),
			})
		}
		if !validApprovalCategories[strings.ToLower(strings.TrimSpace(srv.ApprovalCategory))] {
			errors = append(errors, ValidationError{
				Field:   "mcpServers.approval_category",
				Message: fmt.Sprintf("MCP server %q has unknown approval_category %q", srv.Name, srv.ApprovalCategory),
				Value:   srv.ApprovalCategory,
			})
		}
	}

	// P1-11 usage limits: zero = unlimited; negative caps are meaningless
	// (unlike the -1-disable convention above, engine.UsageLimits.Validate
	// rejects any negative).
	if s.UsageLimits != nil {
		u := s.UsageLimits
		for _, lim := range []struct {
			field string
			value int
		}{
			{"usage_limits.max_steps", u.MaxSteps},
			{"usage_limits.max_requests", u.MaxRequests},
			{"usage_limits.token_budget", u.TokenBudget},
			{"usage_limits.wall_clock_seconds", u.WallClockSeconds},
			{"usage_limits.max_tool_calls", u.MaxToolCalls},
			{"usage_limits.max_turns", u.MaxTurns},
			{"usage_limits.project_token_quota", u.ProjectTokenQuota},
			{"usage_limits.agent_token_quota", u.AgentTokenQuota},
			{"usage_limits.quota_window_seconds", u.QuotaWindowSeconds},
		} {
			if lim.value < 0 {
				errors = append(errors, ValidationError{
					Field:   lim.field,
					Message: "must be >= 0 (0 = unlimited)",
					Value:   fmt.Sprintf("%d", lim.value),
				})
			}
		}
		for _, lim := range []struct {
			field string
			value float64
		}{
			{"usage_limits.max_cost_usd", u.MaxCostUSD},
			{"usage_limits.project_cost_quota_usd", u.ProjectCostQuotaUSD},
			{"usage_limits.agent_cost_quota_usd", u.AgentCostQuotaUSD},
		} {
			if lim.value < 0 {
				errors = append(errors, ValidationError{
					Field:   lim.field,
					Message: "must be >= 0 (0 = unlimited)",
					Value:   fmt.Sprintf("%f", lim.value),
				})
			}
		}
	}

	return ValidationResult{
		Errors: errors,
		Valid:  len(errors) == 0,
	}
}
