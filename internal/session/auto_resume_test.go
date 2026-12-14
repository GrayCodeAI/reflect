package session

import (
	"encoding/json"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

func TestDetectInterruptedSessions_CrashVsCompleted(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())

	_ = Save(&Session{
		ID:   "crashed-sess",
		Name: "Auth work",
		Events: []eventlog.WireEvent{
			{Type: eventlog.TurnStart, Seq: 1, Data: json.RawMessage(`{"turn":1}`)},
			{Type: eventlog.UserMessage, Seq: 2, Data: json.RawMessage(`{"content":"go"}`)},
		},
	})
	_ = Save(&Session{
		ID:   "clean-sess",
		Name: "Finished work",
		Events: []eventlog.WireEvent{
			{Type: eventlog.TurnStart, Seq: 1, Data: json.RawMessage(`{"turn":1}`)},
			{Type: eventlog.TurnEnd, Seq: 2, Data: json.RawMessage(`{"turn":1}`)},
		},
	})

	cfg := DefaultAutoResumeConfig()
	settled := DetectInterruptedSessions(cfg, true)
	if len(settled) != 1 || settled[0].SessionID != "crashed-sess" || settled[0].Action != AutoResumeResume || settled[0].OpenTurn != 1 {
		t.Fatalf("unexpected settled candidates: %+v", settled)
	}

	unsettled := DetectInterruptedSessions(cfg, false)
	if len(unsettled) != 1 || unsettled[0].Action != AutoResumeAsk {
		t.Fatalf("expected unsettled policy AutoResumeAsk, got %+v", unsettled)
	}
}
