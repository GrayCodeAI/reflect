// Package permissions — RememberedRules is the unified rule store (proposal B).
//
// It collapses the four previously separate stores (AutoAllow settings,
// ExactRules stableid store, UnifiedGrants, PermissionMemory) into a single
// table keyed by (tool, identity) with a decision, source, scope, and optional
// expiry. The permission engine consults this one store instead of juggling
// ExactRules + UnifiedGrants + Memory + AutoAllow with implicit precedence.
package permissions

import (
	"slices"
	"sync"
	"time"
)

// RuleSource is an alias for GrantSource so the unified store reuses the
// existing source-priority vocabulary.
type RuleSource = GrantSource

// RuleScope records how broadly a rule applies.
type RuleScope string

const (
	ScopeSession RuleScope = "session"
	ScopeProject RuleScope = "project"
	ScopeGlobal  RuleScope = "global"
)

// RememberedRule is one row in the unified table.
type RememberedRule struct {
	Tool     string
	Identity string // full canonical identity (or "*" for tool-wide)
	Pattern  string // glob pattern for non-exact grants
	Exact    bool
	Allow    bool
	Source   RuleSource
	Scope    RuleScope
	Expires  time.Time // zero = never
	Label    string
}

// Active reports whether the rule is in effect at now.
func (r RememberedRule) Active(now time.Time) bool {
	if r.Expires.IsZero() {
		return true
	}
	return now.Before(r.Expires)
}

// RememberedRules is the single rule store consulted by the permission engine.
type RememberedRules struct {
	mu    sync.RWMutex
	rules []RememberedRule
}

// NewRememberedRules creates an empty store.
func NewRememberedRules() *RememberedRules {
	return &RememberedRules{}
}

// RememberedRuleFromGrant converts a legacy Grant onto the unified rule
// shape. Exact grants carry their literal identity in Pattern; it is copied
// into Identity so Check can match the complete canonical identity.
func RememberedRuleFromGrant(g Grant, scope RuleScope) RememberedRule {
	rule := RememberedRule{
		Tool:    g.Tool,
		Pattern: g.Pattern,
		Exact:   g.Exact,
		Allow:   g.Allow,
		Source:  g.Source,
		Scope:   scope,
		Label:   g.Label,
	}
	if g.Exact {
		rule.Identity = g.Pattern
	}
	if g.Expires != nil {
		rule.Expires = *g.Expires
	}
	return rule
}

// sameRuleTuple reports whether two rules are the same decision rule for
// dedup/removal purposes (provenance label and scope are not significant).
func sameRuleTuple(a, b RememberedRule) bool {
	return a.Tool == b.Tool && a.Identity == b.Identity && a.Pattern == b.Pattern &&
		a.Exact == b.Exact && a.Allow == b.Allow && a.Source == b.Source &&
		a.Expires.Equal(b.Expires)
}

// Add appends a rule unless an identical rule is already present. Dedup
// makes read-once migration of the legacy stores (PermissionMemory,
// UnifiedGrants, persisted exact rules) idempotent: re-running a migration
// or sync never grows the primary store with duplicates.
func (r *RememberedRules) Add(rule RememberedRule) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.rules {
		if sameRuleTuple(existing, rule) {
			return
		}
	}
	r.rules = append(r.rules, rule)
}

// RemoveRule deletes every rule identical (as a decision tuple) to rule.
// It is the removal counterpart of Add for mirrored session rules and for
// reconciling persisted exact rules that were revoked.
func (r *RememberedRules) RemoveRule(rule RememberedRule) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.rules[:0]
	for _, existing := range r.rules {
		if sameRuleTuple(existing, rule) {
			continue
		}
		out = append(out, existing)
	}
	r.rules = out
}

// Remove deletes rules matching tool+identity.
func (r *RememberedRules) Remove(toolName, identity string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.rules[:0]
	for _, g := range r.rules {
		if g.Tool == toolName && g.Identity == identity {
			continue
		}
		out = append(out, g)
	}
	r.rules = out
}

// Rules returns a snapshot copy.
func (r *RememberedRules) Rules() []RememberedRule {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RememberedRule, len(r.rules))
	copy(out, r.rules)
	return out
}

// Check evaluates a tool call against the unified rule set. Returns (allowed, found).
// Precedence: deny > allow, then higher source, then higher specificity (exact > glob).
func (r *RememberedRules) Check(toolName, summary, identity string, now time.Time) (allowed bool, found bool) {
	if r == nil {
		return false, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	toolName = CanonicalToolName(toolName)
	if isShellTool(toolName) {
		return r.checkCommandLocked(toolName, identity, now)
	}
	var winner RememberedRule
	foundWinner := false
	for _, g := range r.rules {
		if !g.Active(now) {
			continue
		}
		if g.Tool != "*" && g.Tool != toolName {
			continue
		}
		if g.Exact && g.Identity != identity {
			continue
		}
		if !g.Exact && g.Pattern != "" && !nameMatches(g.Pattern, summary, g.Allow) {
			continue
		}
		if !foundWinner || grantPrecedesRemembered(g, winner) {
			winner = g
			foundWinner = true
		}
	}
	if !foundWinner {
		return false, false
	}
	return winner.Allow, true
}

// checkCommandLocked judges a shell line by the commands it runs: one denied
// command denies the line, and all of them have to be allowed.
func (r *RememberedRules) checkCommandLocked(toolName, line string, now time.Time) (allowed bool, found bool) {
	var patterns []string
	for _, g := range r.rules {
		if !g.Active(now) || g.Tool != "*" && g.Tool != toolName {
			continue
		}
		switch {
		case g.Allow && g.Exact:
			allowed = allowed || g.Identity == line
		case g.Allow:
			patterns = append(patterns, g.Pattern)
		case g.Exact && slices.Contains(CommandForms(toolName, line), g.Identity),
			!g.Exact && DenyRuleMatches(toolName, g.Pattern, line):
			return false, true
		}
	}
	allowed = allowed || AllowRulesMatch(toolName, patterns, line)
	return allowed, allowed
}

func grantPrecedesRemembered(candidate, current RememberedRule) bool {
	if candidate.Allow != current.Allow {
		return !candidate.Allow // deny first
	}
	if candidate.Source != current.Source {
		return sourceRank(candidate.Source) > sourceRank(current.Source)
	}
	// exact beats glob
	if candidate.Exact != current.Exact {
		return candidate.Exact
	}
	return false
}

func sourceRank(s RuleSource) int {
	switch s {
	case SourceGovernance:
		return 4
	case SourceUserAllow, SourceUserDeny:
		return 3
	case SourceHook:
		return 2
	default:
		return 1
	}
}

// Grants converts the rules active at time.Now() to the legacy Grant
// slice. Expired rules are excluded (the same Active predicate Check
// applies), so the result matches what the decision path consults now.
func (r *RememberedRules) Grants() []Grant {
	return r.GrantsAt(time.Now())
}

// GrantsAt converts the rules active at now to the legacy Grant slice,
// carrying each rule's Expires and Scope into the Grant. Exact rules
// with an empty Pattern report their Identity as the Pattern (the
// literal identity Check matches against).
func (r *RememberedRules) GrantsAt(now time.Time) []Grant {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Grant, 0, len(r.rules))
	for _, g := range r.rules {
		if !g.Active(now) {
			continue
		}
		pattern := g.Pattern
		if g.Exact && pattern == "" {
			pattern = g.Identity
		}
		grant := Grant{
			Tool:    g.Tool,
			Pattern: pattern,
			Exact:   g.Exact,
			Allow:   g.Allow,
			Source:  g.Source,
			Scope:   string(g.Scope),
			Label:   g.Label,
		}
		if !g.Expires.IsZero() {
			expires := g.Expires
			grant.Expires = &expires
		}
		out = append(out, grant)
	}
	return out
}
