package skillcurator

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func curatorCfg(dir string) Config {
	return Config{
		SkillsDir:             dir,
		IdleDaysBeforeArchive: 30,
		IntervalHours:         1,
		StateFile:             filepath.Join(dir, ".curator_state.json"),
	}
}

func freshUsageCount(t *testing.T, dir, name string) int {
	t.Helper()
	c, err := New(curatorCfg(dir))
	if err != nil {
		t.Fatal(err)
	}
	u, ok := c.state.Usage[name]
	if !ok {
		return 0
	}
	return u.UseCount
}

// Two instances constructed before any writes must not lose each other's
// increments or pins: each mutator reloads under the state lock. Without
// reload, c2's save (based on its stale empty state) overwrites c1's work.
func TestCuratorCrossInstanceNoLostUpdates(t *testing.T) {
	dir := t.TempDir()
	cfg := curatorCfg(dir)
	c1, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	c1.RecordUse("hot")
	c2.RecordUse("hot") // stale-loaded c2 must reload, not clobber c1's increment
	c1.RecordUse("hot") // c1 likewise reloads c2's increment

	if got := freshUsageCount(t, dir, "hot"); got != 3 {
		t.Fatalf("use count = %d, want 3 (lost cross-instance increment)", got)
	}

	// Pins survive interleaved saves from the other instance.
	if err := c1.Pin("keep-a"); err != nil {
		t.Fatal(err)
	}
	c2.RecordUse("hot") // would drop keep-a without reload-under-lock
	if err := c2.Pin("keep-b"); err != nil {
		t.Fatal(err)
	}
	c1.RecordUse("hot")

	c3, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !c3.pinned["keep-a"] || !c3.pinned["keep-b"] {
		t.Fatalf("pins = %v, want both keep-a and keep-b", c3.state.Pinned)
	}
	if got := c3.state.Usage["hot"].UseCount; got != 5 {
		t.Fatalf("use count = %d, want 5", got)
	}

	// Unpin by one instance is observed by a reload in the other.
	if err := c2.Unpin("keep-a"); err != nil {
		t.Fatal(err)
	}
	c1.RecordUse("hot") // must not resurrect keep-a from c1's stale pinned set
	c4, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c4.pinned["keep-a"] {
		t.Fatalf("keep-a resurrected after cross-instance unpin: %v", c4.state.Pinned)
	}
	if !c4.pinned["keep-b"] {
		t.Fatalf("keep-b lost: %v", c4.state.Pinned)
	}
}

// Concurrent RecordUse from many independent instances (the fresh-Curator-
// per-call shape of RecordSkillUsage) must produce an exact total, and
// concurrent distinct pins must all survive.
func TestCuratorConcurrentRecordUseExactCounts(t *testing.T) {
	dir := t.TempDir()
	cfg := curatorCfg(dir)
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}

	const goroutines = 16
	const perGoroutine = 3
	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			c, err := New(cfg)
			if err != nil {
				t.Errorf("New: %v", err)
				return
			}
			<-start
			for i := 0; i < perGoroutine; i++ {
				c.RecordUse("hot")
			}
			if err := c.Pin(fmt.Sprintf("pin-%d", g)); err != nil {
				t.Errorf("Pin: %v", err)
			}
		}(g)
	}
	close(start)
	wg.Wait()

	if got, want := freshUsageCount(t, dir, "hot"), goroutines*perGoroutine; got != want {
		t.Fatalf("use count = %d, want exactly %d (lost increments under concurrency)", got, want)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for g := 0; g < goroutines; g++ {
		if name := fmt.Sprintf("pin-%d", g); !c.pinned[name] {
			t.Fatalf("pin %s lost under concurrency; pins = %v", name, c.state.Pinned)
		}
	}
}

// When another holder has the state lock, RecordUse waits only its bounded
// window, skips recording, and returns — then works again after release.
func TestCuratorRecordUseSkipsWhenLockHeld(t *testing.T) {
	dir := t.TempDir()
	cfg := curatorCfg(dir)
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	holder := flock.New(c.stateLockPath())
	if err := holder.Lock(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	c.recordUse("blocked-skill", 100*time.Millisecond)
	elapsed := time.Since(started)
	if err := holder.Unlock(); err != nil {
		t.Fatal(err)
	}

	if elapsed > 5*time.Second {
		t.Fatalf("recordUse blocked %v with lock held, want bounded wait", elapsed)
	}
	if _, statErr := os.Stat(cfg.StateFile); !os.IsNotExist(statErr) {
		t.Fatalf("state file exists after skipped recording (stat err=%v), want no write", statErr)
	}

	// After release, recording works normally.
	c.RecordUse("blocked-skill")
	if got := freshUsageCount(t, dir, "blocked-skill"); got != 1 {
		t.Fatalf("use count after release = %d, want 1", got)
	}
}
