package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/permissions/stableid"
)

// PolicyView must display exactly what the engine consults (the single
// Rules store): migrated session rules, session exact rules, and
// persisted exact rules (once, in the appendix), with expired rules
// hidden. Decisions must be identical before and after PolicyView
// calls (display-only).
func TestPermissionService_PolicyViewMatchesEngineRules(t *testing.T) {
	s := NewPermissionService(nil)
	s.SetAutonomy(safety.AutonomyManual)

	// Migrated session rules (written to legacy Memory, mirrored into Rules).
	s.Memory().AlwaysAllowPattern("Bash:git *")
	s.Memory().AlwaysDenyPattern("Write:*.env")
	// Session exact rule.
	s.Memory().AlwaysAllowExact("Bash", "echo exact-secret")
	// Rules-only rules, added straight to the primary store: one expired,
	// one expiring in the future.
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	s.perm.Rules.Add(permissions.RememberedRule{
		Tool: "Bash", Pattern: "expired-*", Allow: true,
		Source: permissions.SourceUserAllow, Scope: permissions.ScopeSession, Expires: past,
	})
	s.perm.Rules.Add(permissions.RememberedRule{
		Tool: "Bash", Pattern: "future-*", Allow: true,
		Source: permissions.SourceUserAllow, Scope: permissions.ScopeSession, Expires: future,
	})
	// Persisted exact rules (migrated into Rules as tool "*" exact rules).
	store := newExactStore(t)
	s.SetExactRuleStore(store)
	if _, ok := s.RememberExact(stableid.KindCommand, "command\x00git push", "git push", stableid.Deny); !ok {
		t.Fatal("remember exact deny")
	}
	if _, ok := s.RememberExact(stableid.KindCommand, "command\x00make test", "make test", stableid.Allow); !ok {
		t.Fatal("remember exact allow")
	}

	type outcome struct {
		outcome safety.DecisionOutcome
		reason  safety.DecisionReason
	}
	battery := map[string]safety.ToolCallInfo{
		"glob allow":      {Name: "Bash", Args: map[string]interface{}{"command": "git status"}},
		"glob deny":       {Name: "Write", Args: map[string]interface{}{"path": "prod.env"}},
		"session exact":   {Name: "Bash", Args: map[string]interface{}{"command": "echo exact-secret"}},
		"exact deny wins": {Name: "Bash", Args: map[string]interface{}{"command": "git push"}},
		"persisted exact": {Name: "Bash", Args: map[string]interface{}{"command": "make test"}},
		"expired":         {Name: "Bash", Args: map[string]interface{}{"command": "expired-cmd"}},
		"future expiry":   {Name: "Bash", Args: map[string]interface{}{"command": "future-cmd"}},
		"exact no leak":   {Name: "Bash", Args: map[string]interface{}{"command": "echo something-else"}},
		"unrelated asks":  {Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"}},
	}
	evaluate := func() map[string]outcome {
		out := make(map[string]outcome, len(battery))
		for name, info := range battery {
			d := s.EvaluateTool(context.Background(), info)
			out[name] = outcome{d.Outcome, d.Reason}
		}
		return out
	}
	before := evaluate()

	view := s.PolicyView()

	// --- Display set -------------------------------------------------
	grantKeys := map[string]permissions.Grant{}
	for _, g := range view.Grants {
		key := g.Tool + "|" + g.Pattern + "|exact=" + boolTag(g.Exact) + "|allow=" + boolTag(g.Allow)
		if _, dup := grantKeys[key]; dup {
			t.Fatalf("duplicate grant in PolicyView: %s", key)
		}
		grantKeys[key] = g
	}
	for _, want := range []string{
		"Bash|git *|exact=false|allow=true",            // migrated glob allow
		"Write|*.env|exact=false|allow=false",          // migrated glob deny
		"Bash|echo exact-secret|exact=true|allow=true", // session exact
		"Bash|future-*|exact=false|allow=true",         // active future-expiry rule
	} {
		if _, ok := grantKeys[want]; !ok {
			t.Fatalf("PolicyView missing grant %s; got %v", want, keysOf(grantKeys))
		}
	}
	for _, banned := range []string{
		"Bash|expired-*|exact=false|allow=true", // expired rules are hidden
		"*|git push|exact=true|allow=false",     // migrated exact: appendix only
		"*|make test|exact=true|allow=true",     // migrated exact: appendix only
	} {
		if _, leaked := grantKeys[banned]; leaked {
			t.Fatalf("PolicyView must not show %s in Grants (dedupe/appendix); got %v", banned, keysOf(grantKeys))
		}
	}
	if got, ok := grantKeys["Bash|future-*|exact=false|allow=true"]; ok {
		if got.Expires == nil || !got.Expires.Equal(future) {
			t.Fatalf("future grant Expires = %v, want %v carried from Rules", got.Expires, future)
		}
	}
	if len(view.ExactRules) != 2 {
		t.Fatalf("PolicyView ExactRules = %d, want 2 persisted exact rules: %+v", len(view.ExactRules), view.ExactRules)
	}

	// --- Parity with engine decisions -------------------------------
	wantDecisions := map[string]outcome{
		"glob allow":      {safety.DecisionAllow, safety.ReasonGrantAllowed},
		"glob deny":       {safety.DecisionDeny, safety.ReasonGrantDenied},
		"session exact":   {safety.DecisionAllow, safety.ReasonGrantAllowed},
		"exact deny wins": {safety.DecisionDeny, safety.ReasonGrantDenied},
		"persisted exact": {safety.DecisionAllow, safety.ReasonGrantAllowed},
		"expired":         {safety.DecisionAsk, safety.ReasonUserPrompt},
		"future expiry":   {safety.DecisionAllow, safety.ReasonGrantAllowed},
		"exact no leak":   {safety.DecisionAsk, safety.ReasonUserPrompt},
		"unrelated asks":  {safety.DecisionAsk, safety.ReasonUserPrompt},
	}
	for name, want := range wantDecisions {
		if got := before[name]; got != want {
			t.Errorf("decision %q = %+v, want %+v (display/engine parity)", name, got, want)
		}
	}
	if _, found := s.perm.Rules.Check("Bash", "expired-cmd", "expired-cmd", time.Now()); found {
		t.Fatal("Rules.Check must not find the expired rule the view hides")
	}
	if allowed, found := s.perm.Rules.Check("Bash", "future-cmd", "future-cmd", time.Now()); !found || !allowed {
		t.Fatalf("Rules.Check future rule = %v/%v, want true/true", allowed, found)
	}

	// --- Display-only: repeated views (and mutating a returned view)
	// must not change any decision. -------------------------------
	for i := range view.Grants {
		view.Grants[i].Tool = "mutated"
		view.Grants[i].Allow = !view.Grants[i].Allow
	}
	_ = s.PolicyView()
	_ = s.PolicyView()
	if after := evaluate(); !reflect.DeepEqual(before, after) {
		t.Fatalf("decisions changed after PolicyView calls:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func boolTag(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func keysOf(m map[string]permissions.Grant) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
