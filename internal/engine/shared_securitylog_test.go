package engine

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// resetSharedSecurityLogForTest clears the process-wide shared
// securitylog handle so a test scopes its dir assertions to its own temp
// dirs (mirrors resetSharedFileAuditForTest). Registered cleanup closes
// the fd so no handle leaks into later tests.
func resetSharedSecurityLogForTest(t *testing.T) {
	t.Helper()
	reset := func() {
		sharedSecLogMu.Lock()
		defer sharedSecLogMu.Unlock()
		if sharedSecLog != nil {
			sharedSecLog.Close()
		}
		sharedSecLog = nil
		sharedSecLogDir = ""
	}
	reset()
	t.Cleanup(reset)
}

// peekSharedSecurityLog returns the currently cached (dir, handle).
func peekSharedSecurityLog() (string, *securitylog.Log) {
	sharedSecLogMu.Lock()
	defer sharedSecLogMu.Unlock()
	return sharedSecLogDir, sharedSecLog
}

func securityEntries(t *testing.T, dir string) []securitylog.Event {
	t.Helper()
	entries, err := securitylog.Entries(dir)
	if err != nil {
		t.Fatalf("read security log %s: %v", dir, err)
	}
	return entries
}

// One dir resolves to one handle no matter how many sessions/records
// ask for it (including via a "."-spelled alias), and both writers'
// events land in the single chain.
func TestSharedSecurityLogSingleHandlePerDir(t *testing.T) {
	resetSharedSecurityLogForTest(t)
	dir := t.TempDir()

	first, err := sharedSecurityLog(dir)
	if err != nil {
		t.Fatalf("sharedSecurityLog: %v", err)
	}
	again, err := sharedSecurityLog(filepath.Join(dir, "."))
	if err != nil {
		t.Fatalf("sharedSecurityLog alias: %v", err)
	}
	if again != first {
		t.Fatal("same resolved dir must return the identical shared handle")
	}

	sl1 := &securityLog{dir: dir}
	sl2 := &securityLog{dir: dir}
	sl1.record(securitylog.SeverityWarning, "denied", "one", "Bash", "sess-1")
	sl2.record(securitylog.SeverityWarning, "denied", "two", "Bash", "sess-2")

	if cachedDir, cached := peekSharedSecurityLog(); cached != first {
		t.Fatalf("cached handle = %v (dir %q), want the one shared handle", cached, cachedDir)
	}
	entries := securityEntries(t, dir)
	if len(entries) != 2 || entries[0].Detail != "one" || entries[1].Detail != "two" {
		t.Fatalf("entries = %+v, want one/two in the shared chain", entries)
	}
	if entries[0].Seq != 1 || entries[1].Seq != 2 || entries[1].PrevHash != entries[0].Hash {
		t.Fatalf("chain linkage broken: %+v", entries)
	}
	if n, err := securitylog.Verify(dir); err != nil || n != 2 {
		t.Fatalf("Verify = %d, %v; want 2 intact", n, err)
	}
}

// Switching dirs closes the previous handle and reopens on switch-back;
// the chain in each dir continues across the round trip.
func TestSharedSecurityLogDirSwitchReopens(t *testing.T) {
	resetSharedSecurityLogForTest(t)
	dirA := t.TempDir()
	dirB := t.TempDir()

	a1, err := sharedSecurityLog(dirA)
	if err != nil {
		t.Fatal(err)
	}
	slA := &securityLog{dir: dirA}
	slA.record(securitylog.SeverityInfo, "denied", "a-first", "Bash", "s")

	b1, err := sharedSecurityLog(dirB)
	if err != nil {
		t.Fatal(err)
	}
	if b1 == a1 {
		t.Fatal("dir switch must return a different handle")
	}
	if _, err := a1.Append(securitylog.SeverityInfo, "denied", "stale", "Bash", "s"); err == nil || !strings.Contains(err.Error(), "log closed") {
		t.Fatalf("retired handle Append error = %v, want log-closed (switch must close the old fd)", err)
	}
	if cachedDir, cached := peekSharedSecurityLog(); cachedDir != dirB || cached != b1 {
		t.Fatalf("cache after switch = (%q, %v), want dir B handle", cachedDir, cached)
	}

	(&securityLog{dir: dirB}).record(securitylog.SeverityInfo, "denied", "b-first", "Bash", "s")

	a2, err := sharedSecurityLog(dirA)
	if err != nil {
		t.Fatal(err)
	}
	if a2 == a1 {
		t.Fatal("switching back must reopen dir A, not resurrect the closed handle")
	}
	slA.record(securitylog.SeverityInfo, "denied", "a-second", "Bash", "s")

	entriesA := securityEntries(t, dirA)
	if len(entriesA) != 2 || entriesA[0].Detail != "a-first" || entriesA[1].Detail != "a-second" ||
		entriesA[0].Seq != 1 || entriesA[1].Seq != 2 {
		t.Fatalf("dir A entries = %+v, want a-first seq1 then a-second seq2 across the round trip", entriesA)
	}
	if n, err := securitylog.Verify(dirA); err != nil || n != 2 {
		t.Fatalf("Verify dir A = %d, %v; want 2 intact", n, err)
	}
	entriesB := securityEntries(t, dirB)
	if len(entriesB) != 1 || entriesB[0].Detail != "b-first" {
		t.Fatalf("dir B entries = %+v, want only b-first", entriesB)
	}
}

// Eval isolation under the single-entry cache: interleaved caller and
// eval (trial dir) records each land only in their own dir's log, and
// the eval pending-approval chain binds only into the trial dir.
func TestSecurityLogEvalNeverTouchesCallerLog(t *testing.T) {
	resetSharedSecurityLogForTest(t)
	callerDir := t.TempDir()
	trialState := t.TempDir()
	evalDir := filepath.Join(trialState, "security")

	caller := &securityLog{dir: callerDir}
	evalSess := NewEvaluationSession(NewMockClientForTest(), "eval", "mock", "system",
		tool.NewRegistry(), t.TempDir(), trialState, 0)
	// Session wiring must point its security log at the trial dir.
	if got := evalSess.sec.dir; got != evalDir {
		t.Fatalf("eval sec dir = %q, want trial dir %q", got, evalDir)
	}

	caller.record(securitylog.SeverityWarning, "denied", "caller-event", "Bash", "caller-1")
	evalSess.sec.record(securitylog.SeverityWarning, "denied", "trial-event", "Bash", "trial-1")
	caller.record(securitylog.SeverityWarning, "denied", "caller-event-2", "Bash", "caller-1")

	callerEntries := securityEntries(t, callerDir)
	if len(callerEntries) != 2 {
		t.Fatalf("caller entries = %+v, want exactly the 2 caller events", callerEntries)
	}
	for _, e := range callerEntries {
		if strings.Contains(e.Detail, "trial") {
			t.Fatalf("trial event leaked into caller log: %+v", e)
		}
	}
	trialEntries := securityEntries(t, evalDir)
	if len(trialEntries) != 1 || trialEntries[0].Detail != "trial-event" {
		t.Fatalf("trial entries = %+v, want only trial-event", trialEntries)
	}

	// The eval session's pending-approval store chain-binds into the
	// trial dir only: saving through it grows the trial chain, never
	// the caller chain.
	store := evalSess.perms.pendingStore
	if store == nil {
		t.Fatal("eval session has no pending approval store")
	}
	if store.ChainDir != evalDir {
		t.Fatalf("eval store ChainDir = %q, want %q", store.ChainDir, evalDir)
	}
	pe := safety.NewPermissionEngine()
	rec := pe.NewPendingApproval(safety.ToolCallInfo{Name: "Bash", ID: "call-eval", Args: map[string]interface{}{"command": "git status"}}, time.Now().UTC())
	if err := store.Save("eval-session", rec); err != nil {
		t.Fatalf("eval store Save: %v", err)
	}
	if got := len(securityEntries(t, callerDir)); got != 2 {
		t.Fatalf("caller log grew to %d entries after eval Save, want still 2", got)
	}
	trialEntries = securityEntries(t, evalDir)
	if len(trialEntries) != 2 || trialEntries[1].Type != "approval_pending" {
		t.Fatalf("trial entries after Save = %+v, want approval_pending appended", trialEntries)
	}
	if n, err := securitylog.Verify(evalDir); err != nil || n != 2 {
		t.Fatalf("Verify trial = %d, %v; want 2 intact", n, err)
	}
}

// Concurrent appends interleaving two dirs must never fail with
// "log closed" (the cache lock is held across lookup+Append, so a
// switch cannot close a handle mid-append) and must land in the right
// dir's chain.
func TestSharedSecurityLogConcurrentInterleavedDirs(t *testing.T) {
	resetSharedSecurityLogForTest(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	const perDir = 10

	errs := make(chan error, 2*perDir)
	var wg sync.WaitGroup
	for i := 0; i < perDir; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			_, err := appendSharedSecurityLog(dirA, securitylog.SeverityInfo, "denied", "a-event", "Bash", "s")
			errs <- err
		}(i)
		go func(n int) {
			defer wg.Done()
			_, err := appendSharedSecurityLog(dirB, securitylog.SeverityInfo, "denied", "b-event", "Bash", "s")
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent interleaved append: %v", err)
		}
	}
	for dir, detail := range map[string]string{dirA: "a-event", dirB: "b-event"} {
		entries := securityEntries(t, dir)
		if len(entries) != perDir {
			t.Fatalf("dir %s entries = %d, want %d", dir, len(entries), perDir)
		}
		for _, e := range entries {
			if e.Detail != detail {
				t.Fatalf("dir %s contains foreign event %+v", dir, e)
			}
		}
		if n, err := securitylog.Verify(dir); err != nil || n != perDir {
			t.Fatalf("Verify %s = %d, %v; want %d intact", dir, n, err, perDir)
		}
	}
}

// Two pending-approval stores over one ChainDir append through the one
// shared handle (one chain, sequential seqs), and RejectAll appends to
// that same chain — the per-store lazy securitylog.New sites are gone.
func TestPendingApprovalStoreSharedSecurityLog(t *testing.T) {
	resetSharedSecurityLogForTest(t)
	root := t.TempDir()
	chainDir := filepath.Join(root, "securitylog")

	mkStore := func(name string) *FilePendingApprovalStore {
		st := NewFilePendingApprovalStore(filepath.Join(root, name))
		st.ChainDir = chainDir
		return st
	}
	store1 := mkStore("sessions1")
	store2 := mkStore("sessions2")

	pe := safety.NewPermissionEngine()
	rec1 := pe.NewPendingApproval(bashCall("call-1", "git status"), time.Now().UTC())
	if err := store1.Save("sess-a", rec1); err != nil {
		t.Fatalf("store1 Save: %v", err)
	}
	load1, found, err := store1.Load("sess-a", "call-1")
	if err != nil || !found || load1.ChainSeq != 1 || load1.ChainHash == "" {
		t.Fatalf("store1 record = %+v found=%v err=%v, want chain-bound seq 1", load1, found, err)
	}

	_, handleAfterStore1 := peekSharedSecurityLog()

	rec2 := pe.NewPendingApproval(bashCall("call-2", "git status"), time.Now().UTC())
	if err := store2.Save("sess-b", rec2); err != nil {
		t.Fatalf("store2 Save: %v", err)
	}
	load2, found, err := store2.Load("sess-b", "call-2")
	if err != nil || !found || load2.ChainSeq != 2 {
		t.Fatalf("store2 record = %+v found=%v err=%v, want chain-bound seq 2 on the same chain", load2, found, err)
	}
	if _, handleAfterStore2 := peekSharedSecurityLog(); handleAfterStore2 != handleAfterStore1 {
		t.Fatal("two stores on one ChainDir must append through the identical shared handle")
	}

	n, err := store2.RejectAll("sess-b")
	if err != nil || n != 1 {
		t.Fatalf("RejectAll = %d, %v; want 1", n, err)
	}
	entries := securityEntries(t, chainDir)
	if len(entries) != 3 || entries[0].Type != "approval_pending" || entries[1].Type != "approval_pending" ||
		entries[2].Type != "approval_reject_all" {
		t.Fatalf("chain entries = %+v, want pending,pending,reject_all on one chain", entries)
	}
	if n, err := securitylog.Verify(chainDir); err != nil || n != 3 {
		t.Fatalf("Verify = %d, %v; want 3 intact", n, err)
	}
}
