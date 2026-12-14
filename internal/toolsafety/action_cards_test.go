package toolsafety

import "testing"

func TestActionCardStore_AdmissionAndDecision(t *testing.T) {
	sub := NewActionCardStore(true)
	cardMD := "Here you go:\n```action-card\n{\"action\":\"open_pr\",\"title\":\"Create PR\",\"brief\":\"Ready to open PR\",\"details\":{\"branch\":\"feat/x\"}}\n```"
	if _, ok := sub.AdmitAssistantAnswer(1, "m1", cardMD, false); ok {
		t.Fatal("subagent store must never admit action cards")
	}

	root := NewActionCardStore(false)
	prop, ok := root.AdmitAssistantAnswer(1, "m1", cardMD, false)
	if !ok || prop.Action != "open_pr" || prop.Title != "Create PR" {
		t.Fatalf("expected admitted card, got ok=%v prop=%+v", ok, prop)
	}
	// Second block in same turn is suppressed
	if _, ok := root.AdmitAssistantAnswer(1, "m2", cardMD, false); ok {
		t.Fatal("second card in same turn should be ignored")
	}
	if !root.Decide(ActionCardDecision{CardID: "m1", Action: "open_pr", Phase: "accepted"}) {
		t.Fatal("expected Decide to accept known card")
	}
	_, decs := root.Snapshot()
	if decs["m1"].Phase != "accepted" {
		t.Fatalf("unexpected decision state: %+v", decs)
	}
}
