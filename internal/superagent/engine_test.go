package superagent

import "testing"

func TestEngine_IntakeMandateAttentionAndStopLifecycle(t *testing.T) {
	eng := NewEngine(Policy{
		Version:       1,
		AllowedActors: map[string]bool{"alice": true},
		AcceptMode:    ModeRecordOnly,
	})

	// Unauthorized actor ignored
	if out := eng.Receive(Trigger{TriggerID: "t1", Actor: "stranger", ThreadID: "th1", Text: "run"}); out.Decision != DecisionIgnore {
		t.Fatalf("expected unauthorized ignore, got %+v", out)
	}
	// Allowed actor recorded only while ModeRecordOnly
	if out := eng.Receive(Trigger{TriggerID: "t2", Actor: "alice", ThreadID: "th1", Text: "fix bug", ExplicitMention: true}); out.Decision != DecisionRecorded {
		t.Fatalf("expected ModeRecordOnly recorded, got %+v", out)
	}

	eng.SetPolicy(Policy{
		AllowedActors: map[string]bool{"alice": true},
		AcceptMode:    ModeActive,
	})

	// Accept creates Ticket with explicit Mandate
	res := eng.Receive(Trigger{TriggerID: "t3", Actor: "alice", ThreadID: "th1", Text: "fix auth", ExplicitMention: true})
	if res.Decision != DecisionAccept || res.TicketID == "" {
		t.Fatalf("expected accept with ticket id, got %+v", res)
	}
	// Idempotent duplicate trigger does not create a second ticket
	dup := eng.Receive(Trigger{TriggerID: "t3", Actor: "alice", ThreadID: "th1", Text: "fix auth"})
	if !dup.Duplicate {
		t.Fatalf("expected duplicate trigger detection, got %+v", dup)
	}

	if _, err := eng.StartAssignment(res.TicketID, "sess-1", "/repo"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RecordReport(res.TicketID, Report{Kind: ReportWaiting, Summary: "Need API choice", Question: "Use OAuth or PAT?"}); err != nil {
		t.Fatal(err)
	}
	queue := eng.AttentionQueue()
	if len(queue) != 1 || queue[0].Question != "Use OAuth or PAT?" {
		t.Fatalf("expected 1 attention item, got %+v", queue)
	}

	// Ready closes ticket and drops it from attention queue
	_ = eng.RecordReport(res.TicketID, Report{Kind: ReportReady, Summary: "PR opened"})
	if len(eng.AttentionQueue()) != 0 {
		t.Fatal("ready ticket should not require attention")
	}

	// StopTicket blocks future thread follow-ups
	_ = eng.StopTicket(res.TicketID, "done manually")
	fu := eng.Receive(Trigger{TriggerID: "t4", Actor: "alice", ThreadID: "th1", Text: "followup"})
	if fu.RoutedTo == res.TicketID {
		t.Fatal("stopped ticket must not accept follow-ups")
	}
}
