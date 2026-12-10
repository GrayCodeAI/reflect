package permissions

import (
	"testing"
	"time"
)

// Grants must match what Check consults: expired rules are excluded,
// active rules keep their expiry/scope, and exact rules report their
// literal identity as the pattern.
func TestRememberedRules_GrantsFiltersExpiredAndCarriesExpiry(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)

	r := NewRememberedRules()
	r.Add(RememberedRule{Tool: "Bash", Pattern: "git *", Allow: true, Source: SourceUserAllow, Scope: ScopeSession, Expires: future, Label: "active"})
	r.Add(RememberedRule{Tool: "Bash", Pattern: "rm *", Allow: false, Source: SourceUserDeny, Scope: ScopeSession, Expires: past, Label: "expired"})
	r.Add(RememberedRule{Tool: "Bash", Identity: "echo hi", Exact: true, Allow: true, Source: SourceUserAllow, Scope: ScopeSession})

	grants := r.GrantsAt(now)
	if len(grants) != 2 {
		t.Fatalf("GrantsAt = %d grants, want 2 (expired excluded): %+v", len(grants), grants)
	}
	byPattern := map[string]Grant{}
	for _, g := range grants {
		byPattern[g.Pattern] = g
	}
	active, ok := byPattern["git *"]
	if !ok {
		t.Fatalf("active grant missing: %+v", grants)
	}
	if active.Expires == nil || !active.Expires.Equal(future) {
		t.Fatalf("active grant Expires = %v, want %v carried through", active.Expires, future)
	}
	if active.Scope != string(ScopeSession) || active.Label != "active" {
		t.Fatalf("active grant Scope/Label = %q/%q, want session/active", active.Scope, active.Label)
	}
	if _, leaked := byPattern["rm *"]; leaked {
		t.Fatal("expired grant must not be converted")
	}
	exact, ok := byPattern["echo hi"]
	if !ok || !exact.Exact {
		t.Fatalf("exact grant = %+v (present=%v), want identity-as-pattern exact grant", exact, ok)
	}
	if exact.Expires != nil {
		t.Fatalf("never-expiring grant Expires = %v, want nil", exact.Expires)
	}

	// Parity with Check at the same instant: the expired deny is not
	// found, the active allow is.
	if _, found := r.Check("Bash", "rm -rf x", "rm -rf x", now); found {
		t.Fatal("Check must not find the expired rule")
	}
	if allowed, found := r.Check("Bash", "git status", "git status", now); !found || !allowed {
		t.Fatalf("Check active allow = %v/%v, want true/true", allowed, found)
	}
	if allowed, found := r.Check("Bash", "echo hi", "echo hi", now); !found || !allowed {
		t.Fatalf("Check exact allow = %v/%v, want true/true", allowed, found)
	}
}

// Grants() (no explicit now) applies the same expiry filter against the
// wall clock.
func TestRememberedRules_GrantsUsesNow(t *testing.T) {
	r := NewRememberedRules()
	r.Add(RememberedRule{Tool: "Bash", Pattern: "old *", Allow: true, Source: SourceUserAllow, Expires: time.Now().Add(-time.Minute)})
	r.Add(RememberedRule{Tool: "Bash", Pattern: "new *", Allow: true, Source: SourceUserAllow, Expires: time.Now().Add(time.Hour)})
	r.Add(RememberedRule{Tool: "Bash", Pattern: "forever *", Allow: true, Source: SourceUserAllow})

	grants := r.Grants()
	if len(grants) != 2 {
		t.Fatalf("Grants() = %d, want 2 (expired excluded): %+v", len(grants), grants)
	}
	for _, g := range grants {
		if g.Pattern == "old *" {
			t.Fatal("expired grant leaked through Grants()")
		}
	}
}
