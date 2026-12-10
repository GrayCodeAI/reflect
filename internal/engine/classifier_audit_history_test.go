package engine

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
)

// The readback parser strictly inverts formatClassifierDecisionDetail:
// every field the formatter emits round-trips back, including the
// "-" rendering of an empty model.
func TestParseClassifierDecisionDetailRoundTrip(t *testing.T) {
	cases := []safety.ClassifierAuditEntry{
		{Tool: "Bash", Verdict: "approve", Reason: safety.ReasonClassifierApproved, ModelID: "wire-model", Latency: 1500 * time.Microsecond, ArgsHash: "abc123"},
		{Tool: "Write", Verdict: "deny", Reason: safety.ReasonClassifierDenied, ModelID: "", Latency: 0, ArgsHash: "def456"},
		{Tool: "Edit", Verdict: "deny", Reason: safety.ReasonClassifierDangerousBlocked, ModelID: "m2", Latency: 2 * time.Second, ArgsHash: "feed"},
	}
	for _, entry := range cases {
		got, ok := parseClassifierDecisionDetail(formatClassifierDecisionDetail(entry))
		if !ok {
			t.Fatalf("parse of %q failed", formatClassifierDecisionDetail(entry))
		}
		if got.Verdict != entry.Verdict || got.Reason != string(entry.Reason) ||
			got.ModelID != entry.ModelID || got.Latency != entry.Latency || got.ArgsHash != entry.ArgsHash {
			t.Fatalf("round trip = %+v, want verdict/reason/model/latency/hash of %+v", got, entry)
		}
	}
}

// Malformed details are rejected (and skipped by callers), never
// partially parsed.
func TestParseClassifierDecisionDetailMalformed(t *testing.T) {
	bad := []string{
		"",
		"verdict=approve reason=classifier_approved model=m latency=1ms",                            // missing args_hash
		"verdict=approve reason=classifier_approved model=m latency=1ms args_hash=h extra=x",        // extra field
		"reason=classifier_approved verdict=approve model=m latency=1ms args_hash=h",                // wrong order
		"verdict=approve reason=classifier_approved model=m latency=soon args_hash=h",               // unparseable latency
		"verdict=approve reason=classifier_approved model=m latency=1ms args_hash=",                 // empty hash
		"verdict=approve reason= model=m latency=1ms args_hash=h",                                   // empty reason collapses fields
		"user typed a secret sk-live-SECRETVALUE123 into the unconstrained detail field with words", // free text
		"verdict=approve reason=classifier_approved model=a b latency=1ms args_hash=h",              // model with space shifts fields
	}
	for _, detail := range bad {
		if got, ok := parseClassifierDecisionDetail(detail); ok {
			t.Fatalf("parseClassifierDecisionDetail(%q) = %+v, true; want rejected", detail, got)
		}
	}
}

func classifierEvent(seq uint64, tool, detail string) securitylog.Event {
	return securitylog.Event{
		Seq:       seq,
		Type:      "classifier_decision",
		Tool:      tool,
		Detail:    detail,
		Timestamp: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute),
	}
}

// FromEvents filters foreign types, skips malformed details, keeps
// chronological order, and bounds to the most recent n.
func TestClassifierDecisionHistoryFromEventsFiltersAndBounds(t *testing.T) {
	mk := func(verdict, hash string) string {
		return formatClassifierDecisionDetail(safety.ClassifierAuditEntry{
			Verdict: verdict, Reason: safety.ReasonClassifierApproved, ModelID: "m", Latency: time.Millisecond, ArgsHash: hash,
		})
	}
	events := []securitylog.Event{
		{Seq: 1, Type: "denied", Tool: "Bash", Detail: mk("deny", "foreign")}, // foreign type: skipped even though detail parses
		classifierEvent(2, "Bash", mk("approve", "h1")),
		classifierEvent(3, "Bash", "garbage detail"), // malformed: skipped
		classifierEvent(4, "Write", mk("deny", "h2")),
		classifierEvent(5, "Edit", mk("approve", "h3")),
	}
	got := ClassifierDecisionHistoryFromEvents(events, 0)
	if len(got) != 3 {
		t.Fatalf("history = %+v, want 3 records", got)
	}
	if got[0].ArgsHash != "h1" || got[1].ArgsHash != "h2" || got[2].ArgsHash != "h3" {
		t.Fatalf("history order/hashes = %+v, want chronological h1,h2,h3", got)
	}
	if got[1].Tool != "Write" || got[1].Seq != 4 || got[1].Verdict != "deny" {
		t.Fatalf("record fields not carried from event: %+v", got[1])
	}
	if got[0].Time.Hour() != 9 || got[0].Time.Minute() != 2 {
		t.Fatalf("record time = %v, want event timestamp", got[0].Time)
	}

	latest := ClassifierDecisionHistoryFromEvents(events, 1)
	if len(latest) != 1 || latest[0].ArgsHash != "h3" {
		t.Fatalf("bounded history = %+v, want only latest h3", latest)
	}
	if got := ClassifierDecisionHistoryFromEvents(nil, 10); len(got) != 0 {
		t.Fatalf("nil events history = %+v, want empty", got)
	}
}

// Default bound is 50 and oversized requests cap at the max.
func TestClassifierDecisionHistoryBounds(t *testing.T) {
	var events []securitylog.Event
	for i := 1; i <= 600; i++ {
		events = append(events, classifierEvent(uint64(i), "Bash",
			formatClassifierDecisionDetail(safety.ClassifierAuditEntry{
				Verdict: "approve", Reason: safety.ReasonClassifierApproved, ModelID: "m", Latency: time.Microsecond, ArgsHash: fmt.Sprintf("h%d", i),
			})))
	}
	if got := ClassifierDecisionHistoryFromEvents(events, 0); len(got) != 50 || got[0].ArgsHash != "h551" || got[49].ArgsHash != "h600" {
		t.Fatalf("default-bounded history len=%d first=%v last=%v, want 50 most recent h551..h600", len(got), got[0].ArgsHash, got[len(got)-1].ArgsHash)
	}
	if got := ClassifierDecisionHistoryFromEvents(events, 100000); len(got) != 500 {
		t.Fatalf("max-bounded history len=%d, want 500", len(got))
	}
}

// End to end: decisions recorded through recordClassifierDecision
// read back from the session's security log with every field intact
// and no raw secret anywhere in the rendered text.
func TestSessionClassifierAuditHistoryReadsSecurityLog(t *testing.T) {
	s, dir := newClassifierAuditSession(t)
	_ = dir
	entries := []safety.ClassifierAuditEntry{
		{Tool: "Bash", Verdict: "approve", Reason: safety.ReasonClassifierApproved, ModelID: "wire-model", Latency: 1500 * time.Microsecond, ArgsHash: "hash-one"},
		{Tool: "Write", Verdict: "deny", Reason: safety.ReasonClassifierDenied, ModelID: "", Latency: 0, ArgsHash: "hash-two"},
		{Tool: "Bash", Verdict: "approve", Reason: safety.ReasonClassifierApproved, ModelID: "wire-model", Latency: time.Millisecond, ArgsHash: "hash-three"},
	}
	for _, e := range entries {
		s.recordClassifierDecision(e)
	}
	// A foreign entry with a parseable-looking detail must not appear.
	s.secLog().record(securitylog.SeverityInfo, "denied", formatClassifierDecisionDetail(entries[0]), "Bash", "")

	got, err := s.ClassifierAuditHistory(0)
	if err != nil {
		t.Fatalf("ClassifierAuditHistory: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("history = %+v, want the 3 classifier decisions only", got)
	}
	for i, want := range entries {
		if got[i].Verdict != want.Verdict || got[i].Reason != string(want.Reason) || got[i].ModelID != want.ModelID ||
			got[i].Latency != want.Latency || got[i].ArgsHash != want.ArgsHash || got[i].Tool != want.Tool {
			t.Fatalf("record %d = %+v, want %+v", i, got[i], want)
		}
	}

	text := s.ClassifierAuditHistoryText(2)
	for _, fragment := range []string{
		"Classifier Audit History (last 2):",
		"verdict=deny reason=classifier_denied model=- latency=0s args_sha256=hash-two",
		"args_sha256=hash-three",
	} {
		if !strings.Contains(text, fragment) {
			t.Fatalf("history text %q missing %q", text, fragment)
		}
	}
	if strings.Contains(text, "hash-one") {
		t.Fatalf("bounded history text leaked the dropped oldest entry: %q", text)
	}
}

// An absent security log is a clear empty history, not an error.
func TestSessionClassifierAuditHistoryAbsentLog(t *testing.T) {
	s, _ := newClassifierAuditSession(t)
	s.sec = &securityLog{dir: filepath.Join(t.TempDir(), "no-such-dir")}

	got, err := s.ClassifierAuditHistory(10)
	if err != nil || len(got) != 0 {
		t.Fatalf("absent-log history = %+v, %v; want empty, nil", got, err)
	}
	if text := s.ClassifierAuditHistoryText(10); text != "No classifier decisions in security log history yet." {
		t.Fatalf("absent-log text = %q, want clear empty message", text)
	}
}
