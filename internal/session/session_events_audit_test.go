package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// G08 pinning tests: the audit found the session log already append-only,
// versioned (v0/v1), and replayable — these tests pin those invariants plus
// the readJSONL future-version gate added with the audit.

// TestLegacyV0JSONLLoadsWithoutNewFields constructs a pre-v1 session file
// (meta without format_version, message lines only — no events, no
// branch_summary) and asserts it still loads with messages intact.
func TestLegacyV0JSONLLoadsWithoutNewFields(t *testing.T) {
	dir := freshSessionsDir(t)
	id := "audit-legacy-v0"
	body := strings.Join([]string{
		`{"type":"session_meta","id":"` + id + `","model":"m","provider":"p","created_at":"2026-01-01T00:00:00Z"}`,
		`{"role":"user","content":"hello legacy"}`,
		`{"role":"assistant","content":"hi there"}`,
		``,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadFromDir(dir, id)
	if err != nil {
		t.Fatalf("legacy v0 load: %v", err)
	}
	if len(s.Messages) != 2 || s.Messages[0].Content != "hello legacy" || s.Messages[1].Content != "hi there" {
		t.Fatalf("messages = %+v", s.Messages)
	}
	if len(s.Events) != 0 {
		t.Fatalf("v0 session must have no event spine, got %d events", len(s.Events))
	}
	if s.BranchSummary != "" {
		t.Fatalf("branch_summary = %q, want empty on legacy file", s.BranchSummary)
	}
}

// TestFutureFormatVersionRejectedOnJSONLLoad pins the G08 gate: a meta line
// declaring format_version beyond this build must fail loud instead of
// being silently misread (matching generations/eventlog behaviour).
func TestFutureFormatVersionRejectedOnJSONLLoad(t *testing.T) {
	dir := freshSessionsDir(t)
	id := "audit-future-v42"
	body := "{\"type\":\"session_meta\",\"id\":\"" + id + "\",\"format_version\":42}\n" +
		"{\"role\":\"user\",\"content\":\"from the future\"}\n"
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFromDir(dir, id)
	if err == nil {
		t.Fatal("expected future format_version to be rejected")
	}
	if !errors.Is(err, eventlog.ErrForeignFormatVersion) {
		t.Fatalf("error = %v, want wrap of ErrForeignFormatVersion", err)
	}
}

// TestMigratePathAdjacency pins stepwise migration: every step exists
// within [0, SessionFormatVersion], jumps decompose into steps, and
// out-of-range/downgrade paths are refused.
func TestMigratePathAdjacency(t *testing.T) {
	if steps, ok := MigratePath(0, 0); !ok || len(steps) != 0 {
		t.Fatalf("MigratePath(0,0) = %v,%v", steps, ok)
	}
	if steps, ok := MigratePath(0, SessionFormatVersion); !ok || len(steps) != SessionFormatVersion || steps[len(steps)-1] != SessionFormatVersion {
		t.Fatalf("MigratePath(0,%d) = %v,%v", SessionFormatVersion, steps, ok)
	}
	if _, ok := MigratePath(0, SessionFormatVersion+1); ok {
		t.Fatal("path beyond supported version must be refused")
	}
	if _, ok := MigratePath(1, 0); ok {
		t.Fatal("downgrade path must be refused")
	}
	versions := SupportedFormatVersions()
	if len(versions) != SessionFormatVersion+1 || versions[0] != 0 || versions[len(versions)-1] != SessionFormatVersion {
		t.Fatalf("SupportedFormatVersions = %v", versions)
	}
}

// TestForkRecordsLineageAndBranchSummary pins G10: forks persist
// parent_session_id and a deterministic branch_summary through the meta line.
func TestForkRecordsLineageAndBranchSummary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	original := &Session{
		ID: "audit-fork-origin",
		Messages: []Message{
			{Role: "user", Content: "first question about auth"},
			{Role: "assistant", Content: "answer one"},
			{Role: "user", Content: "second question"},
		},
	}
	if err := Save(original); err != nil {
		t.Fatal(err)
	}
	forked, err := Fork("audit-fork-origin", 1)
	if err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if forked.ParentSessionID != "audit-fork-origin" {
		t.Fatalf("ParentSessionID = %q", forked.ParentSessionID)
	}
	if !strings.Contains(forked.BranchSummary, "fork of audit-fork-origin at message 1") ||
		!strings.Contains(forked.BranchSummary, "first question about auth") {
		t.Fatalf("BranchSummary = %q", forked.BranchSummary)
	}
	loaded, err := Load(forked.ID)
	if err != nil {
		t.Fatalf("Load fork: %v", err)
	}
	if loaded.ParentSessionID != "audit-fork-origin" || loaded.BranchSummary != forked.BranchSummary {
		t.Fatalf("persisted lineage = %q / %q", loaded.ParentSessionID, loaded.BranchSummary)
	}
}

// TestCloneSessionCopiesAndStampsLineage pins G10 clone: whole-session copy
// under a new ID, source untouched, clone lineage stamped.
func TestCloneSessionCopiesAndStampsLineage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	original := &Session{
		ID:       "audit-clone-src",
		Messages: []Message{{Role: "user", Content: "clone me please"}},
	}
	if err := Save(original); err != nil {
		t.Fatal(err)
	}
	clone, err := CloneSession("audit-clone-src", "audit-clone-dst")
	if err != nil {
		t.Fatalf("CloneSession: %v", err)
	}
	if clone.ID != "audit-clone-dst" || clone.ParentSessionID != "audit-clone-src" {
		t.Fatalf("clone = %+v", clone)
	}
	if !strings.Contains(clone.BranchSummary, "clone of audit-clone-src") {
		t.Fatalf("BranchSummary = %q", clone.BranchSummary)
	}
	if len(clone.Messages) != 1 || clone.Messages[0].Content != "clone me please" {
		t.Fatalf("clone messages = %+v", clone.Messages)
	}
	src, err := Load("audit-clone-src")
	if err != nil || src.Name != "" || src.ParentSessionID != "" {
		t.Fatalf("source mutated: %+v, %v", src, err)
	}
	if _, err := CloneSession("audit-clone-src", "audit-clone-src"); err == nil {
		t.Fatal("clone onto source ID must fail")
	}
}

// TestRenameTitleSetsDisplayName pins G10 picker rename: title changes
// without touching the ID, persists, and is rejected when blank.
func TestRenameTitleSetsDisplayName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &Session{ID: "audit-title", Messages: []Message{{Role: "user", Content: "hi"}}}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	if err := RenameTitle("audit-title", "  My Session  "); err != nil {
		t.Fatalf("RenameTitle: %v", err)
	}
	got, err := Load("audit-title")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "My Session" || got.ID != "audit-title" {
		t.Fatalf("renamed = id %q name %q", got.ID, got.Name)
	}
	if err := RenameTitle("audit-title", "   "); err == nil {
		t.Fatal("blank title must fail")
	}
}

// TestLegacyCompactionFactsWithoutSegmentIDsDecode pins G20 backward
// compatibility: compaction facts written before tombstone pointers have
// no segment_ids field and must still decode with a nil pointer slice.
func TestLegacyCompactionFactsWithoutSegmentIDsDecode(t *testing.T) {
	legacyPrune := json.RawMessage(`{"strategy":"smart","messages":7}`)
	legacySummary := json.RawMessage(`{"summary":"old summary"}`)
	legacyFact := json.RawMessage(`{"strategy":"smart","tokens_before":100,"tokens_after":10}`)
	events, err := eventlog.DecodeWire([]eventlog.WireEvent{
		{Type: eventlog.CompactionPrune, Seq: 1, Data: legacyPrune},
		{Type: eventlog.CompactionSummary, Seq: 2, Data: legacySummary},
		{Type: eventlog.SessionCompacted, Seq: 3, Data: legacyFact},
	})
	if err != nil {
		t.Fatalf("DecodeWire legacy compaction facts: %v", err)
	}
	prune, ok := events[0].Data.(eventlog.CompactionPruneFact)
	if !ok || prune.Messages != 7 || prune.SegmentIDs != nil {
		t.Fatalf("prune = %+v (%T)", events[0].Data, events[0].Data)
	}
	if _, ok := events[1].Data.(eventlog.CompactionSummaryFact); !ok {
		t.Fatalf("summary payload = %T", events[1].Data)
	}
	if _, ok := events[2].Data.(eventlog.CompactionFact); !ok {
		t.Fatalf("legacy fact payload = %T", events[2].Data)
	}
}
