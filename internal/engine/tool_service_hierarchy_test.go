package engine

import (
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/config"
)

// hierarchyBudgetService returns a ToolService with an explicit session
// hierarchy budget (bypassing the env resolution).
func hierarchyBudgetService(budget int) *ToolService {
	s := NewToolService(nil)
	s.hierarchyBudgetBytes = budget
	return s
}

func hierarchyDelivered(s *ToolService) int {
	s.hierarchyMu.Lock()
	defer s.hierarchyMu.Unlock()
	return s.hierarchyDeliveredBytes
}

func hierarchyIsSeen(s *ToolService, path string) bool {
	s.hierarchyMu.Lock()
	defer s.hierarchyMu.Unlock()
	return s.hierarchySeen[path]
}

func TestHierarchyClaimDeliveredBytesAccountingExact(t *testing.T) {
	s := hierarchyBudgetService(1000)

	// Full delivery consumes exactly the delivered bytes.
	allowed, ok := s.ClaimHierarchyInstruction("/a.md", 400)
	if !ok || allowed != 400 {
		t.Fatalf("claim A: allowed=%d ok=%v, want 400/true", allowed, ok)
	}
	// A second claim for the in-flight path is refused.
	if _, ok := s.ClaimHierarchyInstruction("/a.md", 400); ok {
		t.Fatal("in-flight duplicate claim must be refused")
	}
	s.SettleHierarchyInstruction("/a.md", 400)
	if got := hierarchyDelivered(s); got != 400 {
		t.Fatalf("delivered after A settle = %d, want exactly 400", got)
	}
	if !hierarchyIsSeen(s, "/a.md") {
		t.Fatal("fully delivered A must be marked seen")
	}
	if _, ok := s.ClaimHierarchyInstruction("/a.md", 400); ok {
		t.Fatal("seen A must never re-claim")
	}

	// Session-capped claim: allowed is the remaining budget, and a
	// partial settle consumes only what was delivered (the rest of the
	// reservation is released, not burned).
	allowed, ok = s.ClaimHierarchyInstruction("/b.md", 800)
	if !ok || allowed != 600 {
		t.Fatalf("claim B: allowed=%d ok=%v, want 600/true (1000-400 remaining)", allowed, ok)
	}
	s.SettleHierarchyInstruction("/b.md", 250)
	if got := hierarchyDelivered(s); got != 650 {
		t.Fatalf("delivered after partial B settle = %d, want exactly 650 (400+250)", got)
	}
	// 250 < candidate 800 and < partial threshold: not seen, re-claimable
	// with the released reservation back in the pool.
	if hierarchyIsSeen(s, "/b.md") {
		t.Fatal("stub-partial B must not be marked seen")
	}
	allowed, ok = s.ClaimHierarchyInstruction("/b.md", 800)
	if !ok || allowed != 350 {
		t.Fatalf("re-claim B: allowed=%d ok=%v, want 350/true (1000-650 remaining)", allowed, ok)
	}
	s.SettleHierarchyInstruction("/b.md", 350)
	if got := hierarchyDelivered(s); got != 1000 {
		t.Fatalf("delivered after B drain = %d, want exactly budget 1000", got)
	}
}

func TestHierarchyClaimTruncatedAwayDoesNotBurnClaim(t *testing.T) {
	s := hierarchyBudgetService(5000)

	allowed, ok := s.ClaimHierarchyInstruction("/truncated.md", 3000)
	if !ok || allowed != 3000 {
		t.Fatalf("claim: allowed=%d ok=%v, want 3000/true", allowed, ok)
	}
	// The per-call formatter truncated this file away entirely.
	s.SettleHierarchyInstruction("/truncated.md", 0)
	if got := hierarchyDelivered(s); got != 0 {
		t.Fatalf("delivered after 0-byte settle = %d, want 0", got)
	}
	if hierarchyIsSeen(s, "/truncated.md") {
		t.Fatal("truncated-away file must not burn its claim")
	}
	// The reservation was released in full: the next call re-claims the
	// whole candidate and can deliver it.
	allowed, ok = s.ClaimHierarchyInstruction("/truncated.md", 3000)
	if !ok || allowed != 3000 {
		t.Fatalf("re-claim: allowed=%d ok=%v, want 3000/true", allowed, ok)
	}
	s.SettleHierarchyInstruction("/truncated.md", 3000)
	if got := hierarchyDelivered(s); got != 3000 {
		t.Fatalf("delivered after redelivery = %d, want 3000", got)
	}
	if !hierarchyIsSeen(s, "/truncated.md") {
		t.Fatal("fully redelivered file must be marked seen")
	}
}

func TestHierarchyClaimPartialThresholdRule(t *testing.T) {
	s := hierarchyBudgetService(1 << 20)
	threshold := config.HierarchyPartialClaimThresholdBytes

	// Partial delivery of exactly the threshold counts as delivered even
	// though the block was not fully sent (no resume offset exists).
	if _, ok := s.ClaimHierarchyInstruction("/big-threshold.md", 40000); !ok {
		t.Fatal("claim big-threshold failed")
	}
	s.SettleHierarchyInstruction("/big-threshold.md", threshold)
	if !hierarchyIsSeen(s, "/big-threshold.md") {
		t.Fatal("partial delivery at threshold must burn the claim")
	}
	if _, ok := s.ClaimHierarchyInstruction("/big-threshold.md", 40000); ok {
		t.Fatal("threshold-delivered file must not re-claim")
	}

	// One byte below the threshold is a stub: bytes count, claim survives.
	if _, ok := s.ClaimHierarchyInstruction("/big-stub.md", 40000); !ok {
		t.Fatal("claim big-stub failed")
	}
	s.SettleHierarchyInstruction("/big-stub.md", threshold-1)
	if hierarchyIsSeen(s, "/big-stub.md") {
		t.Fatal("sub-threshold partial must not burn the claim")
	}
	if got, want := hierarchyDelivered(s), 2*threshold-1; got != want {
		t.Fatalf("delivered = %d, want exactly %d (both partials counted)", got, want)
	}

	// A small file delivered in full is seen even though its size is
	// below the threshold.
	if _, ok := s.ClaimHierarchyInstruction("/small.md", 50); !ok {
		t.Fatal("claim small failed")
	}
	s.SettleHierarchyInstruction("/small.md", 50)
	if !hierarchyIsSeen(s, "/small.md") {
		t.Fatal("fully delivered small file must be marked seen")
	}
}

func TestHierarchyClaimBudgetExhaustionStopsDelivery(t *testing.T) {
	s := hierarchyBudgetService(500)

	if allowed, ok := s.ClaimHierarchyInstruction("/a.md", 300); !ok || allowed != 300 {
		t.Fatalf("claim A: allowed=%d ok=%v, want 300/true", allowed, ok)
	}
	s.SettleHierarchyInstruction("/a.md", 300)

	// The tail of the budget is allowed piecemeal, then nothing more.
	allowed, ok := s.ClaimHierarchyInstruction("/b.md", 300)
	if !ok || allowed != 200 {
		t.Fatalf("claim B: allowed=%d ok=%v, want 200/true (500-300 remaining)", allowed, ok)
	}
	s.SettleHierarchyInstruction("/b.md", 200)
	if got := hierarchyDelivered(s); got != 500 {
		t.Fatalf("delivered = %d, want exactly exhausted budget 500", got)
	}

	if _, ok := s.ClaimHierarchyInstruction("/c.md", 10); ok {
		t.Fatal("exhausted budget must refuse new files")
	}
	// B was partially delivered below threshold and below candidate, so
	// it is not "seen" — but with the budget exhausted it still cannot
	// re-claim. Exhaustion, not dedup, is what stops delivery now.
	if hierarchyIsSeen(s, "/b.md") {
		t.Fatal("partial B must not be marked seen")
	}
	if _, ok := s.ClaimHierarchyInstruction("/b.md", 300); ok {
		t.Fatal("exhausted budget must refuse re-claim of partial B")
	}
}

func TestHierarchyClaimSettleDefenses(t *testing.T) {
	s := hierarchyBudgetService(1000)

	// Settle without a reservation is a no-op (no panic, no charge).
	s.SettleHierarchyInstruction("/never-claimed.md", 500)
	if got := hierarchyDelivered(s); got != 0 {
		t.Fatalf("delivered after orphan settle = %d, want 0", got)
	}

	// Over-delivery past the reservation is clamped to the reservation
	// so the session total can never exceed the budget via settle.
	if _, ok := s.ClaimHierarchyInstruction("/a.md", 100); !ok {
		t.Fatal("claim A failed")
	}
	s.SettleHierarchyInstruction("/a.md", 9999)
	if got := hierarchyDelivered(s); got != 100 {
		t.Fatalf("delivered after over-delivery settle = %d, want clamped 100", got)
	}

	// Non-positive candidates never claim.
	if _, ok := s.ClaimHierarchyInstruction("/zero.md", 0); ok {
		t.Fatal("zero candidate must not claim")
	}
	if _, ok := s.ClaimHierarchyInstruction("/neg.md", -5); ok {
		t.Fatal("negative candidate must not claim")
	}
}

func TestHierarchyClaimConcurrentReservationsRespectBudget(t *testing.T) {
	const budget = 100000
	s := hierarchyBudgetService(budget)

	type result struct {
		path    string
		allowed int
		ok      bool
	}
	results := make(chan result, 20)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := string(rune('a'+i)) + ".md"
			allowed, ok := s.ClaimHierarchyInstruction("/concurrent/"+path, 10000)
			results <- result{path: "/concurrent/" + path, allowed: allowed, ok: ok}
		}(i)
	}
	wg.Wait()
	close(results)

	granted := 0
	allowedSum := 0
	for r := range results {
		if !r.ok {
			continue
		}
		granted++
		allowedSum += r.allowed
		s.SettleHierarchyInstruction(r.path, r.allowed)
	}
	if granted != 10 || allowedSum != budget {
		t.Fatalf("granted=%d allowedSum=%d, want exactly 10 claims / %d bytes", granted, allowedSum, budget)
	}
	if got := hierarchyDelivered(s); got != budget {
		t.Fatalf("delivered = %d, want exactly %d", got, budget)
	}
}

func TestHierarchySessionBudgetEnvOverride(t *testing.T) {
	t.Setenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES", "1234")
	s := NewToolService(nil)
	allowed, ok := s.ClaimHierarchyInstruction("/env.md", 9999)
	if !ok || allowed != 1234 {
		t.Fatalf("claim with env budget: allowed=%d ok=%v, want 1234/true", allowed, ok)
	}
	s.SettleHierarchyInstruction("/env.md", 1234)
	if _, ok := s.ClaimHierarchyInstruction("/env2.md", 1); ok {
		t.Fatal("env-sized budget must be exhausted after 1234 delivered bytes")
	}

	// Invalid env falls back to the documented default on a fresh service.
	t.Setenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES", "not-a-number")
	s2 := NewToolService(nil)
	allowed, ok = s2.ClaimHierarchyInstruction("/env.md", config.DefaultHierarchySessionBudgetBytes+1)
	if !ok || allowed != config.DefaultHierarchySessionBudgetBytes {
		t.Fatalf("claim with invalid env: allowed=%d ok=%v, want default %d/true",
			allowed, ok, config.DefaultHierarchySessionBudgetBytes)
	}
}

func TestHierarchyBudgetStatusPeekAccuracy(t *testing.T) {
	s := hierarchyBudgetService(1000)

	assertStatus := func(stage string, wantDelivered, wantBudget, wantRemaining, wantSeen int) {
		t.Helper()
		d, b, r, seen := s.HierarchyBudgetStatus()
		if d != wantDelivered || b != wantBudget || r != wantRemaining || seen != wantSeen {
			t.Fatalf("%s: status=(delivered=%d budget=%d remaining=%d seen=%d), want (%d,%d,%d,%d)",
				stage, d, b, r, seen, wantDelivered, wantBudget, wantRemaining, wantSeen)
		}
	}

	assertStatus("initial", 0, 1000, 1000, 0)

	// In-flight reservation reduces remaining but charges nothing yet.
	if _, ok := s.ClaimHierarchyInstruction("/a.md", 400); !ok {
		t.Fatal("claim A failed")
	}
	assertStatus("A reserved", 0, 1000, 600, 0)

	s.SettleHierarchyInstruction("/a.md", 400)
	assertStatus("A settled full", 400, 1000, 600, 1)

	// Session-capped reservation drains the peeked remaining to 0.
	allowed, ok := s.ClaimHierarchyInstruction("/b.md", 800)
	if !ok || allowed != 600 {
		t.Fatalf("claim B: allowed=%d ok=%v, want 600/true", allowed, ok)
	}
	assertStatus("B reserved (exhausted peek)", 400, 1000, 0, 1)

	// Sub-threshold partial: bytes count, file not marked delivered.
	s.SettleHierarchyInstruction("/b.md", 250)
	assertStatus("B stub partial", 650, 1000, 350, 1)

	// Re-claim delivers the rest of the budget; still not "seen"
	// (350 < candidate 800 and < partial threshold), seen stays 1.
	if _, ok := s.ClaimHierarchyInstruction("/b.md", 800); !ok {
		t.Fatal("re-claim B failed")
	}
	s.SettleHierarchyInstruction("/b.md", 350)
	assertStatus("budget drained", 1000, 1000, 0, 1)

	// Peek is read-only: repeated calls agree, and a nil service is zeros.
	if d, b, r, seen := s.HierarchyBudgetStatus(); d != 1000 || b != 1000 || r != 0 || seen != 1 {
		t.Fatalf("repeat peek = (%d,%d,%d,%d), want unchanged (1000,1000,0,1)", d, b, r, seen)
	}
	var nilSvc *ToolService
	if d, b, r, seen := nilSvc.HierarchyBudgetStatus(); d != 0 || b != 0 || r != 0 || seen != 0 {
		t.Fatalf("nil-service peek = (%d,%d,%d,%d), want all zero", d, b, r, seen)
	}
}

func TestHierarchyClaimZeroValueServiceUsesDefaultBudget(t *testing.T) {
	t.Setenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES", "")
	s := &ToolService{}
	allowed, ok := s.ClaimHierarchyInstruction("/zero-value.md", 100)
	if !ok || allowed != 100 {
		t.Fatalf("zero-value claim: allowed=%d ok=%v, want 100/true", allowed, ok)
	}
	s.SettleHierarchyInstruction("/zero-value.md", 100)
	if !hierarchyIsSeen(s, "/zero-value.md") {
		t.Fatal("zero-value service must settle and mark seen")
	}
}
