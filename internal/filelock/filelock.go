// Package filelock provides shared advisory file locking for reflect's
// cross-process read/modify/write cycles. It is a leaf package (stdlib +
// gofrs/flock only) so any internal caller can use it without import
// cycles: neither skillcurator nor permissions nor securitylog needs to
// depend on each other for a lock primitive.
//
// Every acquisition uses a fresh flock handle. Flock locks are per
// open-file-description, so distinct handles — other instances, other
// processes, other goroutines — genuinely contend, whereas one shared
// handle would not exclude same-process callers on the same fd. The lock
// file is intentionally retained after unlock: flock ownership, not its
// presence, provides exclusion, and the kernel releases it when a holder
// crashes.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// defaultRetryDelay bounds the TryLockContext poll interval when the
// caller passes a non-positive retry delay. Callers with their own retry
// cadence (e.g. skillcurator) pass it explicitly and keep their constant.
const defaultRetryDelay = 10 * time.Millisecond

// Lock creates the lock file's parent directory (0750) if needed, then
// acquires an exclusive flock on path, blocking until any other holder
// releases. The returned unlock function releases the lock; it is safe to
// call more than once.
func Lock(path string) (func(), error) {
	f, err := newHandle(path)
	if err != nil {
		return nil, err
	}
	if err := f.Lock(); err != nil {
		return nil, fmt.Errorf("lock file: %w", err)
	}
	return func() { _ = f.Unlock() }, nil
}

// TryLockContext is Lock bounded by ctx: it retries acquisition every
// retryDelay until ctx expires. On expiry it reports locked=false with a
// nil error, matching the contract skillcurator's lockState has always
// exposed to RecordUse (skip the best-effort recording rather than stall).
// A non-positive retryDelay uses a 10ms poll interval. The returned
// unlock function is nil unless locked is true.
func TryLockContext(ctx context.Context, path string, retryDelay time.Duration) (func(), bool, error) {
	f, err := newHandle(path)
	if err != nil {
		return nil, false, err
	}
	if retryDelay <= 0 {
		retryDelay = defaultRetryDelay
	}
	ok, err := f.TryLockContext(ctx, retryDelay)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lock file: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	return func() { _ = f.Unlock() }, true, nil
}

func newHandle(path string) (*flock.Flock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	return flock.New(path), nil
}
