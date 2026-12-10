package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// G20 tombstone tests: with REFLECT_COMPACTION_TOMBSTONE=1 the compaction
// facts reference the persisted verbatim segment; with it off the events
// are byte-identical to legacy logs (nil segment_ids omitted).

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

func TestRecordCompactionTombstonePointerGated(t *testing.T) {
	// Gate off (default): no pointers anywhere.
	t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "")
	s := testSession(t, 128000)
	s.lastCompactionSegment = "segment_0007.md"
	s.lastCompactionMsgDelta = 5
	s.lastCompactionSummary = "early summary"
	s.recordCompaction("smart", 1000, 100, false)
	for typ, ids := range segmentIDsByType(t, s) {
		if ids != nil {
			t.Fatalf("gate off: %s segment_ids = %v, want nil", typ, ids)
		}
	}

	// Gate on: prune, summary, and legacy facts all point at the segment.
	t.Setenv("REFLECT_COMPACTION_TOMBSTONE", "1")
	s2 := testSession(t, 128000)
	s2.lastCompactionSegment = "segment_0007.md"
	s2.lastCompactionMsgDelta = 5
	s2.lastCompactionSummary = "early summary"
	s2.recordCompaction("smart", 1000, 100, false)
	got := segmentIDsByType(t, s2)
	for _, typ := range []eventlog.Type{eventlog.CompactionPrune, eventlog.CompactionSummary, eventlog.SessionCompacted} {
		ids, ok := got[typ]
		if !ok || len(ids) != 1 || ids[0] != "segment_0007.md" {
			t.Fatalf("gate on: %s segment_ids = %v (present %v)", typ, ids, ok)
		}
	}
	// The wire shape must omit the field entirely when gated off.
	raw, err := json.Marshal(eventlog.CompactionPruneFact{Strategy: "smart", Messages: 5})
	if err != nil || string(raw) != `{"strategy":"smart","messages":5}` {
		t.Fatalf("legacy wire shape changed: %s (%v)", raw, err)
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
