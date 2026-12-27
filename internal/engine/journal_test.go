package engine

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestJournaledAppendKeepsTranscriptAndProjectionInSync(t *testing.T) {
	ps := NewPersistenceService(nil)

	// No journal yet: appends do not panic and behave like plain transcript writes.
	ps.AppendUserJournaled(types.RelayMessage{Role: "user", Content: "pre-journal"})
	if got := ps.MessageCount(); got != 1 {
		t.Fatalf("messages = %d, want 1", got)
	}
	if got := ps.JournalProjection(); got != nil {
		t.Fatalf("projection = %v, want nil when no journal attached", got)
	}

	ps.SetJournal(eventlog.New(nil))
	want := []types.RelayMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	}
	ps.SetRawMessages(nil) // reset transcript; journal still holds prior facts
	ps.AppendUserJournaled(want[0])
	ps.AppendAssistantJournaled(want[1])

	got := ps.Messages()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Messages() = %+v, want %+v", got, want)
	}
	proj := ps.JournalProjection()
	if !reflect.DeepEqual(proj, want) {
		t.Fatalf("JournalProjection() = %+v, want %+v", proj, want)
	}
}

func TestJournaledAppendPreservesToolFactoryRoundTrip(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	in := types.RelayMessage{
		Role:    "assistant",
		Content: "did tool call",
		ToolUse: []types.ToolCall{
			{ID: "tc1", Name: "Read", Arguments: map[string]interface{}{"path": "/x"}},
		},
	}
	ps.AppendAssistantJournaled(in)
	ps.AppendUserJournaled(types.RelayMessage{
		Role:    "user",
		Content: "tool result",
		ToolResults: []types.ToolResult{
			{ToolUseID: "tc1", Content: "content!", IsError: false},
		},
	})

	proj := ps.JournalProjection()
	if len(proj) != 2 {
		t.Fatalf("projected %d messages, want 2", len(proj))
	}
	if len(proj[0].ToolUse) != 1 || proj[0].ToolUse[0].ID != "tc1" {
		t.Fatalf("tool call not reconstructed: %+v", proj[0].ToolUse)
	}
	if len(proj[1].ToolResults) != 1 || proj[1].ToolResults[0].Content != "content!" {
		t.Fatalf("tool result not reconstructed: %+v", proj[1].ToolResults)
	}
	// The live transcript must equal the projection for the same appends.
	if !reflect.DeepEqual(ps.Messages(), proj) {
		t.Fatalf("transcript != projection: %+v vs %+v", ps.Messages(), proj)
	}
}

func TestAddUserAddAssistantRoutesThroughJournal(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("hello")
	ps.AddAssistant("hi")
	want := []types.RelayMessage{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
	}
	if got := ps.Messages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Messages() = %+v, want %+v", got, want)
	}
	if got := ps.JournalProjection(); !reflect.DeepEqual(got, want) {
		t.Fatalf("JournalProjection() = %+v, want %+v", got, want)
	}
}

func TestReconstructiblePassesForJournaledTranscript(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("hello")
	ps.AddAssistant("hi")
	if err := ps.Reconstructible(); err != nil {
		t.Fatalf("Reconstructible() = %v, want nil", err)
	}
}

func TestReconstructibleStaysConsistentAfterFullClear(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("hello")
	ps.AddAssistant("hi")
	// SetRawMessages now journals a compaction prune on shrink, so the
	// projection realigns instead of diverging.
	ps.SetRawMessages(nil)
	if err := ps.Reconstructible(); err != nil {
		t.Fatalf("Reconstructible() after clear = %v, want nil", err)
	}
	if got := len(ps.JournalProjection()); got != 0 {
		t.Fatalf("projection = %d messages, want 0", got)
	}
}

func TestReconstructibleFailsOnDirectTranscriptTamper(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("hello")
	// Bypass SetRawMessages (the journal-syncing path) and write the
	// transcript directly: the invariant must still report the divergence.
	ps.mu.Lock()
	ps.messages = nil
	ps.mu.Unlock()
	if err := ps.Reconstructible(); err == nil {
		t.Fatal("Reconstructible() = nil, want mismatch after direct transcript tamper")
	}
}

func TestReplayJournalRebuildsLogFromWire(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("hello")
	ps.AddAssistant("hi")
	wire, err := eventlog.MarshalWire(ps.Journal().Snapshot())
	if err != nil {
		t.Fatalf("MarshalWire: %v", err)
	}

	restored := NewPersistenceService(nil)
	log, err := eventlog.Rehydrate(wire, nil)
	if err != nil {
		t.Fatalf("Rehydrate: %v", err)
	}
	restored.SetJournal(log)

	want := []types.RelayMessage{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
	}
	if got := restored.JournalProjection(); !reflect.DeepEqual(got, want) {
		t.Fatalf("JournalProjection() = %+v, want %+v", got, want)
	}
	// The rebuilt log must continue sequence assignment after the largest Seq.
	restored.AppendUserJournaled(types.RelayMessage{Role: "user", Content: "next"})
	if got := restored.JournalProjection(); len(got) != 3 {
		t.Fatalf("projected %d messages after append, want 3", len(got))
	}
}

func TestReplayJournalRejectsInvalidWire(t *testing.T) {
	bad := []eventlog.WireEvent{
		{Type: eventlog.UserMessage, Seq: 2, Data: json.RawMessage(`{"role":"user","content":"b"}`)},
		{Type: eventlog.UserMessage, Seq: 1, Data: json.RawMessage(`{"role":"user","content":"a"}`)},
	}
	if _, err := eventlog.Rehydrate(bad, nil); err == nil {
		t.Fatal("Rehydrate() = nil, want monotonic violation error")
	}
}

func TestJournaledAppendContentPartsRoundTrip(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	img := &types.ImageURLPart{URL: "data:image/png;base64,abc", Detail: "high"}
	in := types.RelayMessage{Role: "user", Content: "see image", ContentParts: []types.ContentPart{{Type: "image_url", ImageURL: img}}}
	ps.AppendUserJournaled(in)
	got := ps.JournalProjection()[0]
	if len(got.ContentParts) != 1 {
		t.Fatalf("content parts = %d, want 1", len(got.ContentParts))
	}
	if got.ContentParts[0].ImageURL == nil || got.ContentParts[0].ImageURL.URL != img.URL {
		t.Fatalf("image part not reconstructed: %+v", got.ContentParts)
	}
}

func TestSetRawMessagesShrinkKeepsJournalReconstructible(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("first")
	ps.AddAssistant("one")
	ps.AddUser("second")
	ps.AddAssistant("two")
	if err := ps.Reconstructible(); err != nil {
		t.Fatalf("baseline not reconstructible: %v", err)
	}
	// Shrink the transcript (compaction / branching): the journal must
	// record a prune so the projection replays to the same length.
	ps.SetRawMessages(ps.Messages()[:2])
	if err := ps.Reconstructible(); err != nil {
		t.Fatalf("Reconstructible() after shrink = %v, want nil", err)
	}
	if got := len(ps.JournalProjection()); got != 2 {
		t.Fatalf("projection = %d messages, want 2", got)
	}
}

func TestTrimIncompleteTurnKeepsJournalReconstructible(t *testing.T) {
	ps := NewPersistenceService(nil)
	ps.SetJournal(eventlog.New(nil))
	ps.AddUser("do it")
	ps.AppendAssistantJournaled(types.RelayMessage{
		Role:    "assistant",
		Content: " ",
		ToolUse: []types.ToolCall{{ID: "t1", Name: "Bash"}},
	})
	// Cancelled before results arrived.
	ps.TrimIncompleteTurn()
	if err := ps.Reconstructible(); err != nil {
		t.Fatalf("Reconstructible() after trim = %v, want nil", err)
	}
	if got := ps.RawMessages(); len(got) != 1 || got[0].Role != "user" {
		t.Fatalf("trimmed transcript = %+v, want just the user message", got)
	}
}

func TestJournaledAssistantUsesLiveTurnAndStep(t *testing.T) {
	log := eventlog.New(nil)
	ps := NewPersistenceService(nil)
	ps.SetJournal(log)
	for turn := 1; turn <= 2; turn++ {
		log.AppendTurnStart(turn)
		for step := 1; step <= 2; step++ {
			log.AppendStepStart(turn, step)
			ps.AddAssistant("response")
			log.AppendStepEnd(turn, step)
		}
		log.AppendTurnEnd(turn, "completed")
	}
	ps.AddAssistant("outside a turn")
	if err := eventlog.ValidateRelations(log.Snapshot()); err != nil {
		t.Fatal(err)
	}
	wire, err := eventlog.MarshalWire(log.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	restored, err := eventlog.Rehydrate(wire, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eventlog.ValidateRelations(restored.Snapshot()); err != nil {
		t.Fatal(err)
	}
}
