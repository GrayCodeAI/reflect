// Vendored from github.com/GrayCodeAI/eagle/policy at v0.0.0-20260902153929-5877bed17503 (MIT, Copyright (c) 2026 GrayCode AI).
// The upstream repository no longer exists; this copy is owned by Reflect as its contract surface.
package policy

import (
	"fmt"
)

// Risk is the severity of a permission or policy verdict.
type Risk int

const (
	RiskLow Risk = iota
	RiskMedium
	RiskHigh
	RiskBlocked
)

// String returns a human-readable risk name.
func (r Risk) String() string {
	switch r {
	case RiskLow:
		return "low"
	case RiskMedium:
		return "medium"
	case RiskHigh:
		return "high"
	case RiskBlocked:
		return "blocked"
	default:
		return fmt.Sprintf("Risk(%d)", int(r))
	}
}

// PermissionVerdict is the unified outcome type for permission subsystems.
type PermissionVerdict struct {
	Allowed    bool    `json:"allowed"`
	Reason     string  `json:"reason,omitempty"`
	Rule       string  `json:"rule,omitempty"`
	Risk       Risk    `json:"risk"`
	Confidence float64 `json:"confidence,omitempty"`
	Source     string  `json:"source,omitempty"`
}

// Allow returns a permissive verdict.
func Allow(reason string) PermissionVerdict {
	return PermissionVerdict{
		Allowed:    true,
		Reason:     reason,
		Risk:       RiskLow,
		Confidence: 1.0,
		Source:     "default",
	}
}

// Deny returns a reject verdict with the given reason and rule.
func Deny(reason, rule string) PermissionVerdict {
	return PermissionVerdict{
		Allowed:    false,
		Reason:     reason,
		Rule:       rule,
		Risk:       RiskBlocked,
		Confidence: 1.0,
		Source:     "rules",
	}
}

// PermissionRequest represents a user-facing approval request.
type PermissionRequest struct {
	ToolName string `json:"tool_name"`
	ToolID   string `json:"tool_id,omitempty"`
	Summary  string `json:"summary,omitempty"`
	// Identity is the untruncated canonical action used for exact permission
	// rules. Summary is presentation-sized and must not be used as identity.
	Identity string `json:"identity,omitempty"`
}
