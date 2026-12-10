package mission

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// dispatchedRecorder records which features the worker func was called for.
type dispatchedRecorder struct {
	mu  sync.Mutex
	ids []string
}

func (r *dispatchedRecorder) wrap(handoffFor func(feat *Feature) *Handoff) WorkerFunc {
	return func(_ context.Context, feat *Feature, _ string, _ Config) (*Handoff, error) {
		r.mu.Lock()
		r.ids = append(r.ids, feat.ID)
		r.mu.Unlock()
		if handoffFor != nil {
			if h := handoffFor(feat); h != nil {
				return h, nil
			}
		}
		return &Handoff{Summary: "done: " + feat.ID, TestsPassed: true}, nil
	}
}

func (r *dispatchedRecorder) sorted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.ids...)
	sort.Strings(out)
	return out
}

func findID(features []Feature, id string) *Feature {
	for i := range features {
		if features[i].ID == id {
			return &features[i]
		}
	}
	return nil
}

// TestMission_Preclaim_OverlappingDeclaredPathsBlockedBeforeDispatch:
// two workers declare overlapping paths (glob vs concrete file inside
// it); the second must be blocked pre-flight and never dispatched.
func TestMission_Preclaim_OverlappingDeclaredPathsBlockedBeforeDispatch(t *testing.T) {
	m := New("test", Config{MaxWorkers: 2, RetryBaseBackoff: 1})
	m.Features = []Feature{
		{ID: "f1", Description: "API handlers", Status: FeaturePending, DeclaredPaths: []string{"internal/api/*.go"}},
		{ID: "f2", Description: "API handler", Status: FeaturePending, DeclaredPaths: []string{"internal/api/handler.go"}},
	}
	rec := &dispatchedRecorder{}

	if err := m.Run(context.Background(), rec.wrap(nil)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if got := rec.sorted(); len(got) != 1 || got[0] != "f1" {
		t.Fatalf("dispatched = %v, want only [f1] (f2 blocked pre-flight)", got)
	}
	f1 := findID(m.Features, "f1")
	f2 := findID(m.Features, "f2")
	if f1.Status != FeatureCompleted {
		t.Errorf("f1 status = %s, want completed", f1.Status)
	}
	if f2.Status != FeatureBlocked {
		t.Fatalf("f2 status = %s, want blocked", f2.Status)
	}
	if !strings.Contains(f2.BlockedReason, "pre-claim denied") || !strings.Contains(f2.BlockedReason, "handler.go") || !strings.Contains(f2.BlockedReason, "held by f1") {
		t.Errorf("f2 BlockedReason = %q, want pre-claim conflict naming handler.go held by f1", f2.BlockedReason)
	}
	if f2.Handoff != nil {
		t.Errorf("f2 handoff = %+v, want nil (worker never ran)", f2.Handoff)
	}
	if m.Status != StatusPartial {
		t.Errorf("mission status = %s, want partial", m.Status)
	}
}

// TestMission_Preclaim_NonOverlappingParallelStillRuns: disjoint
// declared globs (and a feature declaring nothing) all dispatch.
func TestMission_Preclaim_NonOverlappingParallelStillRuns(t *testing.T) {
	m := New("test", Config{MaxWorkers: 3, RetryBaseBackoff: 1})
	m.Features = []Feature{
		{ID: "f1", Description: "A", Status: FeaturePending, DeclaredPaths: []string{"internal/a/*.go", "internal/a/a.go"}},
		{ID: "f2", Description: "B", Status: FeaturePending, DeclaredPaths: []string{"internal/b/*.go"}},
		{ID: "f3", Description: "C (no declared paths)", Status: FeaturePending},
	}
	rec := &dispatchedRecorder{}

	if err := m.Run(context.Background(), rec.wrap(nil)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	got := strings.Join(rec.sorted(), ",")
	if got != "f1,f2,f3" {
		t.Fatalf("dispatched = %v, want [f1 f2 f3]", got)
	}
	if m.Status != StatusCompleted {
		t.Errorf("mission status = %s, want completed", m.Status)
	}
	for i := range m.Features {
		if m.Features[i].Status != FeatureCompleted {
			t.Errorf("feature %s status = %s, want completed", m.Features[i].ID, m.Features[i].Status)
		}
		if m.Features[i].BlockedReason != "" {
			t.Errorf("feature %s BlockedReason = %q, want empty", m.Features[i].ID, m.Features[i].BlockedReason)
		}
	}
}

// TestMission_PostCompletionOverlapSurfaced: two workers with no
// declared paths touch the same file. Both complete (pre-claim cannot
// gate undeclared paths), exactly one ledger reserve wins, and the
// loser surfaces an OverlapWarning instead of the error being discarded.
func TestMission_PostCompletionOverlapSurfaced(t *testing.T) {
	m := New("test", Config{MaxWorkers: 2, RetryBaseBackoff: 1})
	m.Features = []Feature{
		{ID: "f1", Description: "A", Status: FeaturePending},
		{ID: "f2", Description: "B", Status: FeaturePending},
	}
	rec := &dispatchedRecorder{}
	worker := rec.wrap(func(feat *Feature) *Handoff {
		return &Handoff{Summary: "done", FilesChanged: []string{"internal/shared.go"}}
	})

	if err := m.Run(context.Background(), worker); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	warned := 0
	for i := range m.Features {
		if m.Features[i].Status != FeatureCompleted {
			t.Errorf("feature %s status = %s, want completed (backstop, not block)", m.Features[i].ID, m.Features[i].Status)
		}
		if m.Features[i].OverlapWarning != "" {
			warned++
			if !strings.Contains(m.Features[i].OverlapWarning, "internal/shared.go") {
				t.Errorf("feature %s OverlapWarning = %q, want shared.go conflict", m.Features[i].ID, m.Features[i].OverlapWarning)
			}
		}
	}
	if warned != 1 {
		t.Fatalf("OverlapWarning set on %d features, want exactly 1", warned)
	}
	// Merge-time backstop still reports the pair.
	if overlaps := m.DetectOverlaps(); len(overlaps) != 1 {
		t.Fatalf("DetectOverlaps = %+v, want 1 overlap", overlaps)
	}
}

// TestMission_Messenger_WorkerLifecycle: the wired family messenger
// delivers worker start/complete notices to the parent and the
// parent's dispatch notice to each worker.
func TestMission_Messenger_WorkerLifecycle(t *testing.T) {
	messenger := NewFamilyMessenger(FamilyMessengerConfig{MaxPendingPerAgent: 100, Capacity: 100, RefillPerSec: 100})
	m := New("test", Config{MaxWorkers: 2, RetryBaseBackoff: 1, Messenger: messenger})
	m.Features = []Feature{
		{ID: "f1", Description: "A", Status: FeaturePending},
		{ID: "f2", Description: "B", Status: FeaturePending},
	}
	rec := &dispatchedRecorder{}

	if err := m.Run(context.Background(), rec.wrap(nil)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	parentMsgs := m.ReceiveParentMessages()
	hasComplete := map[string]bool{}
	hasStarted := map[string]bool{}
	for _, msg := range parentMsgs {
		if strings.HasPrefix(msg.Content, "complete:") {
			hasComplete[msg.From] = true
		}
		if strings.HasPrefix(msg.Content, "started:") {
			hasStarted[msg.From] = true
		}
		if msg.To != m.ParentAgentID() {
			t.Errorf("parent message To = %q, want %q", msg.To, m.ParentAgentID())
		}
	}
	for _, id := range []string{"f1", "f2"} {
		if !hasStarted[id] {
			t.Errorf("parent received no started notice from %s (msgs=%+v)", id, parentMsgs)
		}
		if !hasComplete[id] {
			t.Errorf("parent received no complete notice from %s (msgs=%+v)", id, parentMsgs)
		}
		childMsgs := messenger.Receive(id)
		foundDispatch := false
		for _, msg := range childMsgs {
			if strings.HasPrefix(msg.Content, "dispatch:") && msg.From == m.ParentAgentID() {
				foundDispatch = true
			}
		}
		if !foundDispatch {
			t.Errorf("worker %s received no dispatch notice from parent (msgs=%+v)", id, childMsgs)
		}
	}
	if pending := messenger.Pending(m.ParentAgentID()); pending != 0 {
		t.Errorf("parent pending after drain = %d, want 0", pending)
	}
}

// TestMission_Messenger_BlockedWorkerNotified: a pre-claim-blocked
// worker never runs but the parent still receives its blocked notice.
func TestMission_Messenger_BlockedWorkerNotified(t *testing.T) {
	messenger := NewFamilyMessenger(FamilyMessengerConfig{MaxPendingPerAgent: 100, Capacity: 100, RefillPerSec: 100})
	m := New("test", Config{MaxWorkers: 2, RetryBaseBackoff: 1, Messenger: messenger})
	m.Features = []Feature{
		{ID: "f1", Description: "A", Status: FeaturePending, DeclaredPaths: []string{"internal/shared.go"}},
		{ID: "f2", Description: "B", Status: FeaturePending, DeclaredPaths: []string{"internal/shared.go"}},
	}
	rec := &dispatchedRecorder{}

	if err := m.Run(context.Background(), rec.wrap(nil)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	msgs := m.ReceiveParentMessages()
	found := false
	for _, msg := range msgs {
		if msg.From == "f2" && strings.HasPrefix(msg.Content, "blocked:") && strings.Contains(msg.Content, "held by f1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("parent received no blocked notice from f2 (msgs=%+v)", msgs)
	}
}

// TestProductionBusAudit is the grep audit from the P0-5 plan: the
// chosen messenger (FamilyMessenger) must have a production caller in
// cmd/ or internal/engine/, and the retired bus must have no
// production constructors left anywhere outside tests.
func TestProductionBusAudit(t *testing.T) {
	scan := func(roots []string, needle string) bool {
		found := false
		for _, root := range roots {
			//go:nosec G113 -- test-local audit over the repo tree; root is a test constant
			_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
					return nil
				}
				data, rErr := os.ReadFile(p)
				if rErr == nil && strings.Contains(string(data), needle) {
					found = true
				}
				return nil
			})
		}
		return found
	}

	if !scan([]string{"../../cmd", "../../internal/engine"}, "NewFamilyMessenger") {
		t.Fatal("audit: no production caller of NewFamilyMessenger in cmd/ or internal/engine/")
	}
	if scan([]string{"../../cmd", "../../internal/engine", "."}, "NewMessageBus") {
		t.Fatal("audit: retired MessageBus still has a production constructor caller")
	}
}
