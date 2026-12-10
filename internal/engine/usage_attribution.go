package engine

import (
	"path/filepath"
	"strings"
)

// UsageAttribution identifies the helper that owns a session's generations
// so the usage ledger can report per-helper spend (subagents, mission
// workers). The zero value means the main interactive session.
type UsageAttribution struct {
	// SubagentID names the spawned helper: a subagent type ("explore",
	// "plan", "general-purpose"), a mission worker, or a validator.
	SubagentID string
	// MissionID links the helper to the multi-agent mission run that
	// spawned it; empty for helpers outside a mission.
	MissionID string
	// QuotaProjectKey is the canonical key for the per-project quota
	// counter: mission workers run in ephemeral worktrees, so keying by
	// WorkingDir() would fragment project spend across dead worktree
	// paths. Empty means key by the session's WorkingDir() (the legacy
	// behaviour for every non-mission session). Producers should pass a
	// CanonicalQuotaProjectKey value; only whitespace is trimmed here.
	QuotaProjectKey string
	// WorktreePath is secondary metadata: the ephemeral worktree the
	// session ran in, stamped onto usage-ledger records for debugging.
	// It is never used as a quota key.
	WorktreePath string
}

func (a UsageAttribution) normalized() UsageAttribution {
	return UsageAttribution{
		SubagentID:      strings.TrimSpace(a.SubagentID),
		MissionID:       strings.TrimSpace(a.MissionID),
		QuotaProjectKey: strings.TrimSpace(a.QuotaProjectKey),
		WorktreePath:    strings.TrimSpace(a.WorktreePath),
	}
}

// CanonicalQuotaProjectKey returns the stable per-project quota key for a
// source repo root: the absolute, cleaned form of dir (empty stays empty).
// It deliberately does no symlink or git-toplevel discovery — callers pass
// the repo root they already operate on (a mission's RepoDir), which in
// the common case equals the interactive session's WorkingDir(), so
// interactive and worker spend land on the same project counter.
func CanonicalQuotaProjectKey(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Clean(dir)
}

// SetUsageAttribution tags every usage-ledger record this session appends
// with the given helper identity (zero value = main session).
func (s *Session) SetUsageAttribution(a UsageAttribution) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.usageAttrib = a.normalized()
	s.mu.Unlock()
}

// usageAttribution returns the session's current helper attribution.
func (s *Session) usageAttribution() UsageAttribution {
	if s == nil {
		return UsageAttribution{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.usageAttrib
}
