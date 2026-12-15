package superagent

import (
	"path/filepath"
	"testing"
)

func TestPersistentEngineAndResolveTicket(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "superagent", "state.json")
	store := NewFileStore(storePath)

	eng, err := NewPersistentEngine(Policy{
		AcceptMode:    ModeActive,
		AllowUnlisted: true,
	}, store)
	if err != nil {
		t.Fatalf("NewPersistentEngine: %v", err)
	}

	out := eng.Receive(Trigger{
		TriggerID:       "trig-1",
		Source:          "github",
		ThreadID:        "pr-42",
		Actor:           "alice",
		Text:            "Implement checkout flow",
		ExplicitMention: true,
	})
	if out.Decision != DecisionAccept || out.TicketID == "" {
		t.Fatalf("expected accept, got %+v", out)
	}
	if err := eng.RecordReport(out.TicketID, Report{
		Kind:     ReportWaiting,
		Summary:  "Mockup ready",
		Question: "Approve checkout mockup?",
	}); err != nil {
		t.Fatalf("RecordReport: %v", err)
	}

	// Reload from disk in a brand-new Engine instance and verify persistence.
	reloaded, err := NewPersistentEngine(Policy{}, store)
	if err != nil {
		t.Fatalf("reload persistent engine: %v", err)
	}
	queue := reloaded.AttentionQueue()
	if len(queue) != 1 || queue[0].TicketID != out.TicketID {
		t.Fatalf("expected 1 persisted attention item, got %+v", queue)
	}

	if err := reloaded.ResolveTicket(out.TicketID, "approve", "Looks great, continue", "bob"); err != nil {
		t.Fatalf("ResolveTicket: %v", err)
	}
	if got := reloaded.AttentionQueue(); len(got) != 0 {
		t.Fatalf("expected empty attention queue after approval, got %+v", got)
	}

	tk, ok := reloaded.Ticket(out.TicketID)
	if !ok || !tk.Open || len(tk.FollowUps) != 1 {
		t.Fatalf("unexpected resolved ticket state: %+v (ok=%v)", tk, ok)
	}
}
