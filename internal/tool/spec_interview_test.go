package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpecInterviewTool_RecordReadAndReuseByProposal(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	activeSlug := ""
	ctx := WithToolContext(context.Background(), &ToolContext{
		SpecSlugGet: func() string { return activeSlug },
		SpecSlugSet: func(s string) { activeSlug = s },
	})

	// Record initial interview decision before Proposal runs.
	raw, _ := json.Marshal(SpecInterviewInput{
		Action:    "record",
		Title:     "payments-checkout",
		Question:  "Which payment processor?",
		Answer:    "Stripe Checkout",
		Decision:  "Use Stripe Checkout hosted flow",
		Rationale: "Minimizes PCI scope",
	})
	out, err := (SpecInterviewTool{}).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("SpecInterview record failed: %v", err)
	}
	if !strings.Contains(out, "Recorded 1 interview decision(s)") {
		t.Fatalf("unexpected record output: %q", out)
	}
	if activeSlug == "" || !strings.HasPrefix(activeSlug, "payments-checkout-") {
		t.Fatalf("expected active slug initialized from title, got %q", activeSlug)
	}
	interviewSlug := activeSlug

	// Record a batch of additional entries.
	batchRaw, _ := json.Marshal(SpecInterviewInput{
		Entries: []SpecInterviewEntry{
			{Question: "Refunds in v1?", Answer: "No, manual via dashboard", Decision: "Defer automated refunds"},
			{Question: "Currencies?", Answer: "USD and EUR"},
		},
	})
	if _, err := (SpecInterviewTool{}).Execute(ctx, batchRaw); err != nil {
		t.Fatalf("SpecInterview batch record failed: %v", err)
	}

	// Read back interview notes.
	readRaw, _ := json.Marshal(SpecInterviewInput{Action: "read"})
	notes, err := (SpecInterviewTool{}).Execute(ctx, readRaw)
	if err != nil {
		t.Fatalf("SpecInterview read failed: %v", err)
	}
	for _, want := range []string{"Stripe Checkout", "Minimizes PCI scope", "Defer automated refunds", "USD and EUR"} {
		if !strings.Contains(notes, want) {
			t.Errorf("interview.md missing %q:\n%s", want, notes)
		}
	}

	// Proposal should reuse the pre-initialized interview slug so both artifacts live together.
	propRaw, _ := json.Marshal(ProposalInput{
		Title:    "payments-checkout",
		Proposal: "Add Stripe Checkout support for subscriptions.",
	})
	if _, err := (ProposalTool{}).Execute(ctx, propRaw); err != nil {
		t.Fatalf("Proposal failed: %v", err)
	}
	if activeSlug != interviewSlug {
		t.Fatalf("Proposal should reuse interview slug %q, got %q", interviewSlug, activeSlug)
	}
	for _, f := range []string{"interview.md", "proposal.md"} {
		p := filepath.Join(dir, ".reflect", "specs", interviewSlug, f)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected %s to exist in shared spec dir: %v", f, err)
		}
	}

	// Reject oversized batches to prevent allocation overflow.
	huge := make([]SpecInterviewEntry, 257)
	for i := range huge {
		huge[i] = SpecInterviewEntry{Question: "q", Answer: "a"}
	}
	hugeRaw, _ := json.Marshal(SpecInterviewInput{Entries: huge})
	if _, err := (SpecInterviewTool{}).Execute(ctx, hugeRaw); err == nil || !strings.Contains(err.Error(), "too many entries") {
		t.Fatalf("expected oversized entries error, got %v", err)
	}
}
