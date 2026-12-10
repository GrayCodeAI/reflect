package filelock_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/filelock"
)

func TestLockCreatesParentDirAndRetainsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json.lock")

	unlock, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	unlock()
	// Double unlock must be safe.
	unlock()

	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("parent dir not created: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file not retained after unlock: %v", err)
	}
}

func TestTryLockContextImmediateWhenFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	unlock, locked, err := filelock.TryLockContext(ctx, path, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("TryLockContext: %v", err)
	}
	if !locked {
		t.Fatal("expected locked=true on a free lock")
	}
	unlock()
}

func TestTryLockContextTimeoutWhenContended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")

	holder, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("holder Lock: %v", err)
	}
	defer holder()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	unlock, locked, err := filelock.TryLockContext(ctx, path, 10*time.Millisecond)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("TryLockContext on expiry must return nil error, got %v", err)
	}
	if locked {
		unlock()
		t.Fatal("expected locked=false while the holder keeps the lock")
	}
	if unlock != nil {
		t.Fatal("expected nil unlock when not locked")
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("TryLockContext returned after %v, before its 150ms bound", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("TryLockContext overshot its bound badly: %v", elapsed)
	}
}

func TestTryLockContextAcquiresAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")

	holder, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("holder Lock: %v", err)
	}

	type result struct {
		unlock func()
		locked bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		unlock, locked, err := filelock.TryLockContext(ctx, path, 10*time.Millisecond)
		done <- result{unlock: unlock, locked: locked, err: err}
	}()

	// Hold briefly so the contender genuinely has to retry, then release.
	time.Sleep(100 * time.Millisecond)
	holder()

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("contender TryLockContext: %v", got.err)
		}
		if !got.locked {
			t.Fatal("expected contender to acquire after release")
		}
		got.unlock()
	case <-time.After(5 * time.Second):
		t.Fatal("contender never acquired the released lock")
	}
}

func TestLockReleaseAllowsReacquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")

	unlock, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	unlock()

	unlock2, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("second Lock after release: %v", err)
	}
	unlock2()
}
