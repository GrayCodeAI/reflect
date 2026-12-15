package ambiguity

import (
	"strings"
	"testing"
)

func TestEvaluateAmbiguityGuardTriggersAndSuppresses(t *testing.T) {
	// 1. Underspecified interactive request with open auth/dashboard choices pauses.
	res := Evaluate(Input{
		Prompt:      "Build an auth dashboard",
		Interactive: true,
	})
	if !res.ShouldPause || res.Score < AmbiguityThreshold {
		t.Fatalf("expected pause for vague auth dashboard prompt, got %+v", res)
	}
	if !strings.Contains(res.SystemHint, "<preflight_ambiguity_guard") {
		t.Fatalf("expected system hint, got %q", res.SystemHint)
	}

	// 2. Concrete specification suppresses pause cleanly.
	concrete := Evaluate(Input{
		Prompt:      "Update internal/server/auth.go to validate JWT tokens against JWKS and add unit tests in internal/server/auth_test.go",
		Interactive: true,
	})
	if concrete.ShouldPause {
		t.Fatalf("concrete file+mechanism prompt should not pause: %+v", concrete)
	}

	// 3. Read-only / explanation query never pauses.
	readonly := Evaluate(Input{
		Prompt:      "Explain how auth and database sessions work",
		Interactive: true,
	})
	if readonly.ShouldPause {
		t.Fatalf("read-only query must not trigger ambiguity pause: %+v", readonly)
	}

	// 4. Non-interactive / eval / subagent turns never pause.
	sub := Evaluate(Input{
		Prompt:      "Build an auth dashboard",
		Interactive: true,
		IsSubAgent:  true,
	})
	if sub.ShouldPause {
		t.Fatalf("subagent should not pause: %+v", sub)
	}
}

func TestEvaluateSuppressedByCAPAMemoryAndInterviewMD(t *testing.T) {
	// Ambiguous request with open auth fork is suppressed once CAPA memory
	// has resolved auth.
	res := Evaluate(Input{
		Prompt:      "Add user auth endpoints with JWT or wait maybe check db",
		Interactive: true,
		Resolved: []ResolvedPreference{
			{
				Question: "Which auth strategy should endpoints use?",
				Answer:   "JWT",
				Topic:    "authentication",
				Keywords: []string{"auth", "authentication", "endpoints", "strategy"},
			},
			{
				Question: "Which db should we use?",
				Answer:   "SQLite",
				Topic:    "storage",
				Keywords: []string{"database", "storage", "sqlite"},
			},
		},
	})
	if len(res.MatchedResolved) == 0 {
		t.Fatal("expected CAPA resolved preferences to match")
	}

	// Interview notes covering auth/ui also settle unresolved topics.
	fromInterview := Evaluate(Input{
		Prompt:      "Build an auth dashboard",
		Interactive: true,
		InterviewMD: "## Q: Auth & UI stack?\n- **Decision:** OAuth2 + React Tailwind dashboard\n",
	})
	if len(fromInterview.UnresolvedTopics) != 0 {
		t.Fatalf("expected interview.md to resolve topics, still got %v", fromInterview.UnresolvedTopics)
	}
	if fromInterview.ShouldPause {
		t.Fatalf("expected no pause once interview.md settled forks: %+v", fromInterview)
	}

	block := FormatResolvedPreferencesBlock(res.MatchedResolved, 4)
	if !strings.Contains(block, "<capa_clarification_memory>") || !strings.Contains(block, "JWT") {
		t.Fatalf("unexpected CAPA memory block:\n%s", block)
	}
}
