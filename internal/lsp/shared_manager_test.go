package lsp

import (
	"path/filepath"
	"runtime"
	"testing"
)

// Shared managers are process-lifetime by design (see
// SharedManagerFromProject): tests here intentionally do not Close
// them, for the same reason production does not.

func TestSharedManagerFromProjectIdentity(t *testing.T) {
	dir := t.TempDir()
	a := SharedManagerFromProject(dir)
	if a == nil {
		t.Fatal("SharedManagerFromProject returned nil")
	}
	// Lexical spellings of the same directory share one manager.
	if b := SharedManagerFromProject(dir + string(filepath.Separator)); b != a {
		t.Fatal("trailing-slash spelling returned a different manager")
	}
	if c := SharedManagerFromProject(filepath.Join(dir, ".")); c != a {
		t.Fatal("\"/./\" spelling returned a different manager")
	}
	// A different directory gets a different manager.
	other := SharedManagerFromProject(t.TempDir())
	if other == a {
		t.Fatal("different directories returned the same manager")
	}
	// The unshared constructor still builds independent managers.
	fresh := NewManagerFromProject(dir)
	defer func() { _ = fresh.Close() }()
	if fresh == a {
		t.Fatal("NewManagerFromProject must remain the unshared constructor")
	}
}

func TestSharedManagerGoroutinesStableAcrossCalls(t *testing.T) {
	dir := t.TempDir()
	_ = SharedManagerFromProject(dir) // warm: the one reaper for dir now exists
	afterFirst := runtime.NumGoroutine()

	for i := 0; i < 20; i++ {
		if got := SharedManagerFromProject(dir); got == nil {
			t.Fatal("SharedManagerFromProject returned nil")
		}
	}
	// Repeated same-dir calls must not mint new reaper goroutines
	// (small bound for unrelated runtime churn).
	if delta := runtime.NumGoroutine() - afterFirst; delta > 2 {
		t.Fatalf("goroutine count grew by %d across repeated shared-manager calls, want ~0", delta)
	}
}
