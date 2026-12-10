package lsp

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

// Shared managers are process-lifetime by design (see
// SharedManagerFromProject): tests here intentionally do not Close
// them, for the same reason production does not — except the shutdown
// test below, which exercises CloseSharedManagers explicitly.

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

func TestCloseSharedManagersClosesAndClears(t *testing.T) {
	dir := t.TempDir()
	m := SharedManagerFromProject(dir)
	if err := CloseSharedManagers(); err != nil {
		t.Fatalf("CloseSharedManagers: %v", err)
	}
	if !m.closed.Load() {
		t.Fatal("shared manager not closed after CloseSharedManagers")
	}
	err := m.Execute(context.Background(), "go", true, func(*LSPClient) error { return nil })
	if !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("closed manager Execute err = %v, want ErrManagerClosed", err)
	}
	// Cache cleared: the next call builds a fresh manager.
	fresh := SharedManagerFromProject(dir)
	if fresh == m {
		t.Fatal("SharedManagerFromProject returned the closed manager after CloseSharedManagers")
	}
	if fresh.closed.Load() {
		t.Fatal("fresh manager is closed")
	}
	// Idempotent second close (also cleans up the fresh manager).
	if err := CloseSharedManagers(); err != nil {
		t.Fatalf("second CloseSharedManagers: %v", err)
	}
	if !fresh.closed.Load() {
		t.Fatal("fresh manager not closed by second CloseSharedManagers")
	}
}
