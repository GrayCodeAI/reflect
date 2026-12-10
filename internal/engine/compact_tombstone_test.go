package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// G20 tombstone tests. Tombstone pointers are DEFAULT-ON
// (improve3-batch-c): unset enables segment capture + segment_ids
// pointers; REFLECT_COMPACTION_TOMBSTONE=0 (or false/no/off) is the opt-out
// restoring legacy byte-identical events. Unrecognised values fail safe to
// the default (enabled), matching flags.envEnabled(defaultOn=true) and
// QueueModesEnabled.

func segmentIDsByType(t *testing.T, s *Session) map[eventlog.Type][]string {
	t.Helper()
	j := s.Persistence().Journal()
	if j == nil {
		t.Fatal("session has no journal")
	}
	out := map[eventlog.Type][]string{}
	for _, ev := range j.Snapshot() {
		switch f := ev.Data.(type) {
		case eventlog.CompactionPruneFact:
			out[eventlog.CompactionPrune] = f.SegmentIDs
		case eventlog.CompactionSummaryFact:
			out[eventlog.CompactionSummary] = f.SegmentIDs
		case eventlog.CompactionFact:
			out[eventlog.SessionCompacted] = f.SegmentIDs
		}
	}
	return out
}

// marshaledCompactionFacts returns the JSON wire bytes of each compaction
// fact in the journal, keyed by event type.
func marshaledCompactionFacts(t *testing.T, s *Session) map[eventlog.Type]string {
	t.Helper()
	j := s.Persistence().Journal()
	if j == nil {
		t.Fatal("session has no journal")
	}
	out := map[eventlog.Type]string{}
	for _, ev := range j.Snapshot() {
		switch ev.Data.(type) {
		case eventlog.CompactionPruneFact, eventlog.CompactionSummaryFact, eventlog.CompactionFact:
			raw, err := json.Marshal(ev.Data)
			if err != nil {
				t.Fatalf("marshal %s fact: %v", ev.Type, err)
			}
			out[ev.Type] = string(raw)
		}
	}
	return out
}

func assertSegmentPointers(t *testing.T, s *Session, want string, types ...eventlog.Type) {
	t.Helper()
	got := segmentIDsByType(t, s)
	for _, typ := range types {
		ids, ok := got[typ]
		if !ok || len(ids) != 1 || ids[0] != want {
			t.Fatalf("%s segment_ids = %v (present %v), want [%s]", typ, ids, ok, want)
		}
	}
}

func assertNoSegmentPointers(t *testing.T, s *Session) {
	t.Helper()
	for typ, ids := range segmentIDsByType(t, s) {
		if ids != nil {
			t.Fatalf("opt-out: %s segment_ids = %v, want nil", typ, ids)
		}
	}
	for typ, raw := range marshaledCompactionFacts(t, s) {
		if strings.Contains(raw, "segment_ids") {
			t.Fatalf("opt-out: %s wire %s must not carry segment_ids", typ, raw)
		}
	}
}

func TestCompactionTombstoneEnabledDefaultOn(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want bool
	}{
		{"unset-empty", "", true},
		{"explicit-on-1", "1", true},
		{"explicit-on-true", "true", true},
		{"explicit-on-yes", "yes", true},
		{"explicit-on-on", "on", true},
		{"explicit-on-case-space", " TRUE ", true},
		{"opt-out-0", "0", false},
		{"opt-out-false", "false", false},
		{"opt-out-no", "no", false},
		{"opt-out-off", "off", false},
		{"opt-out-case-space", " Off ", false},
		// Invalid values fail safe to the default (enabled): a typo retains
		// originals instead of silently dropping the audit link.
		{"invalid-banana", "banana", true},
		{"invalid-2", "2", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REFLECT_COMPACTION_TOMBSTONE", tc.env)
			if got := CompactionTombstoneEnabled(); got != tc.want {
				t.Fatalf("CompactionTombstoneEnabled() with %q = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

func TestRecordCompactionTombstonePointerGated(t *testing.T) {
	// Default (unset): pointers on prune, summary, and legacy facts.
	t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
	s := testSession(t, 128000)
	s.lastCompactionSegment = "segment_0007.md"
	s.lastCompactionMsgDelta = 5
	s.lastCompactionSummary = "early summary"
	s.recordCompaction("smart", 1000, 100, false)
	assertSegmentPointers(t, s, "segment_0007.md",
		eventlog.CompactionPrune, eventlog.CompactionSummary, eventlog.SessionCompacted)

	// Opt-out (=0): no pointers anywhere, and the emitted fact bytes are
	// byte-identical to the legacy (pre-tombstone) wire shape.
	t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "0")
	s2 := testSession(t, 128000)
	s2.lastCompactionSegment = "segment_0007.md"
	s2.lastCompactionMsgDelta = 5
	s2.lastCompactionSummary = "early summary"
	s2.recordCompaction("smart", 1000, 100, false)
	assertNoSegmentPointers(t, s2)
	wire := marshaledCompactionFacts(t, s2)
	wantWire := map[eventlog.Type]string{
		eventlog.CompactionPrune:   `{"strategy":"smart","messages":5}`,
		eventlog.CompactionSummary: `{"summary":"early summary"}`,
		eventlog.SessionCompacted:  `{"strategy":"smart","tokens_before":1000,"tokens_after":100}`,
	}
	for typ, want := range wantWire {
		if wire[typ] != want {
			t.Fatalf("opt-out legacy wire %s = %s, want %s", typ, wire[typ], want)
		}
	}
	// The zero-value fact shape must also omit the field entirely.
	raw, err := json.Marshal(eventlog.CompactionPruneFact{Strategy: "smart", Messages: 5})
	if err != nil || string(raw) != `{"strategy":"smart","messages":5}` {
		t.Fatalf("legacy wire shape changed: %s (%v)", raw, err)
	}
}

// assertSegmentRetained fails unless the session's tombstone segment was
// persisted under persistID and retains the marker verbatim. It returns the
// segment base name.
func assertSegmentRetained(t *testing.T, s *Session, persistID, marker string) string {
	t.Helper()
	seg := s.lastCompactionSegment
	if seg == "" {
		t.Fatal("compaction must record a tombstone segment by default")
	}
	path := filepath.Join(compact.SegmentsDir(persistID), seg)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("segment file %s: %v", path, err)
	}
	if !strings.Contains(string(body), marker) {
		t.Fatalf("segment %s does not retain %q:\n%s", seg, marker, body)
	}
	return seg
}

// recordAfterStrategy asserts the retained segment and the prune/legacy
// pointers emitted by recordCompaction after a strategy run.
func recordAfterStrategy(t *testing.T, s *Session, persistID, marker string) {
	t.Helper()
	seg := assertSegmentRetained(t, s, persistID, marker)
	assertSegmentPointers(t, s, seg, eventlog.CompactionPrune, eventlog.SessionCompacted)
}

// TestCompactionStrategiesEmitTombstoneByDefault covers the three G20
// capture strategies — smart summary, split-turn, and boundary truncate —
// end to end under the default (unset) gate: each must persist the dropped
// range verbatim and emit segment_ids pointers by default.
func TestCompactionStrategiesEmitTombstoneByDefault(t *testing.T) {
	t.Run("truncate", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-truncate")
		msgs := makeMessages(40)
		msgs[10].Content = "truncate-dropped-verbatim-marker"
		s.Persistence().SetRawMessages(msgs)

		s.compact(context.Background())
		s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
		s.recordCompaction("truncate", 1000, 100, false)

		recordAfterStrategy(t, s, "tombstone-truncate", "truncate-dropped-verbatim-marker")
	})

	t.Run("smart", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-smart")
		msgs := makeMessages(40)
		msgs[5].Content = "smart-dropped-verbatim-marker"
		s.Persistence().SetRawMessages(msgs)

		s.smartCompact(context.Background())
		kept := s.Persistence().RawMessages()
		if len(kept) == 0 || !strings.Contains(kept[0].Content, "[Conversation summary]") {
			t.Fatalf("smart summary path not taken; first kept message = %+v", kept)
		}
		s.lastCompactionMsgDelta = 40 - len(kept)
		s.recordCompaction("smart", 1000, 100, false)

		recordAfterStrategy(t, s, "tombstone-smart", "smart-dropped-verbatim-marker")
	})

	t.Run("split", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-split")
		msgs := makeMessages(40)
		msgs[5].Content = "split-dropped-verbatim-marker"
		msgs[35] = types.RelayMessage{Role: "user", Content: strings.Repeat("x", 20000)}
		s.Persistence().SetRawMessages(msgs)

		s.smartCompact(context.Background()) // SplitTurnNeeded fires → splitTurnCompact
		s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
		s.recordCompaction("split", 1000, 100, false)

		recordAfterStrategy(t, s, "tombstone-split", "split-dropped-verbatim-marker")
	})
}

// TestCompactionTombstoneOptOutStrategies: with =0 the gated-capture
// strategies (truncate, split) write no segment and emit no pointers, and
// the smart path emits no pointers (its segment retention is unconditional
// pre-G20 behaviour, so only the events are asserted legacy there).
func TestCompactionTombstoneOptOutStrategies(t *testing.T) {
	assertNoSegmentCaptured := func(t *testing.T, s *Session, persistID string) {
		t.Helper()
		if s.lastCompactionSegment != "" {
			t.Fatalf("opt-out capture: lastCompactionSegment = %q, want empty", s.lastCompactionSegment)
		}
		entries, err := os.ReadDir(compact.SegmentsDir(persistID))
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read segments dir: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("opt-out capture wrote segment files: %v", entries)
		}
	}

	t.Run("truncate", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "0")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-optout-truncate")
		s.Persistence().SetRawMessages(makeMessages(40))

		s.compact(context.Background())
		assertNoSegmentCaptured(t, s, "tombstone-optout-truncate")
		s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
		s.recordCompaction("truncate", 1000, 100, false)
		assertNoSegmentPointers(t, s)
	})

	t.Run("split", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "off")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-optout-split")
		msgs := makeMessages(40)
		msgs[35] = types.RelayMessage{Role: "user", Content: strings.Repeat("x", 20000)}
		s.Persistence().SetRawMessages(msgs)

		s.smartCompact(context.Background())
		assertNoSegmentCaptured(t, s, "tombstone-optout-split")
		s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
		s.recordCompaction("split", 1000, 100, false)
		assertNoSegmentPointers(t, s)
	})

	t.Run("smart", func(t *testing.T) {
		storage.SetTestDirs(t, t.TempDir())
		t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "false")
		s := testSession(t, 128000)
		s.SetPersistID("tombstone-optout-smart")
		s.Persistence().SetRawMessages(makeMessages(40))

		s.smartCompact(context.Background())
		s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
		s.recordCompaction("smart", 1000, 100, false)
		assertNoSegmentPointers(t, s)
	})
}

// TestTombstonedCompactionFactsRoundTripSessionLoad: a tombstoned
// compaction survives session Save/Load with its segment_ids intact and
// the referenced segment file still on disk.
func TestTombstonedCompactionFactsRoundTripSessionLoad(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
	s := testSession(t, 128000)
	s.SetPersistID("tombstone-roundtrip")
	msgs := makeMessages(40)
	msgs[10].Content = "roundtrip-dropped-verbatim-marker"
	s.Persistence().SetRawMessages(msgs)

	s.compact(context.Background())
	seg := assertSegmentRetained(t, s, "tombstone-roundtrip", "roundtrip-dropped-verbatim-marker")
	s.lastCompactionMsgDelta = 40 - len(s.Persistence().RawMessages())
	s.lastCompactionSummary = "roundtrip summary"
	s.recordCompaction("truncate", 1000, 100, false)
	assertSegmentPointers(t, s, seg,
		eventlog.CompactionPrune, eventlog.CompactionSummary, eventlog.SessionCompacted)

	wire, err := eventlog.MarshalWire(s.Persistence().Journal().Snapshot())
	if err != nil {
		t.Fatalf("MarshalWire journal: %v", err)
	}
	persisted := &session.Session{
		ID:       "tombstone-roundtrip",
		Model:    "test-model",
		Provider: "test",
		Messages: session.FromRuntimeMessages(s.Persistence().RawMessages()),
		Events:   wire,
	}
	if err := session.Save(persisted); err != nil {
		t.Fatalf("session.Save: %v", err)
	}
	loaded, err := session.Load("tombstone-roundtrip")
	if err != nil {
		t.Fatalf("session.Load: %v", err)
	}
	events, err := eventlog.DecodeWire(loaded.Events)
	if err != nil {
		t.Fatalf("DecodeWire loaded events: %v", err)
	}
	byType := map[eventlog.Type][]string{}
	for _, ev := range events {
		switch f := ev.Data.(type) {
		case eventlog.CompactionPruneFact:
			byType[eventlog.CompactionPrune] = f.SegmentIDs
		case eventlog.CompactionSummaryFact:
			byType[eventlog.CompactionSummary] = f.SegmentIDs
		case eventlog.CompactionFact:
			byType[eventlog.SessionCompacted] = f.SegmentIDs
		}
	}
	for _, typ := range []eventlog.Type{eventlog.CompactionPrune, eventlog.CompactionSummary, eventlog.SessionCompacted} {
		ids := byType[typ]
		if len(ids) != 1 || ids[0] != seg {
			t.Fatalf("loaded %s segment_ids = %v, want [%s]", typ, ids, seg)
		}
	}
}

// The segment writer retains originals on disk and stamps the session's
// tombstone pointer with the file's base name.
func TestPersistCompactionSegmentRetainsOriginals(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	s := testSession(t, 128000)
	s.SetPersistID("tombstone-sess")
	msgs := []types.RelayMessage{
		{Role: "user", Content: "verbatim original question"},
		{Role: "assistant", Content: "verbatim original answer"},
	}
	s.persistCompactionSegment(msgs)
	if s.lastCompactionSegment == "" {
		t.Fatal("persistCompactionSegment must record the segment name")
	}
	path := filepath.Join(compact.SegmentsDir("tombstone-sess"), s.lastCompactionSegment)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("segment file: %v", err)
	}
	if !strings.Contains(string(body), "verbatim original question") {
		t.Fatalf("segment does not retain originals:\n%s", body)
	}
}
