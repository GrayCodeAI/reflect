package tool

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// closeCountingMCPClient is a tracking fake for CloseAllMCPServers tests.
type closeCountingMCPClient struct {
	closes atomic.Int32
	alive  atomic.Bool
	err    error
}

func newCloseCountingMCPClient(err error) *closeCountingMCPClient {
	c := &closeCountingMCPClient{err: err}
	c.alive.Store(true)
	return c
}

func (c *closeCountingMCPClient) CallTool(context.Context, string, map[string]interface{}) (string, error) {
	return "ok", nil
}

func (c *closeCountingMCPClient) Close() error {
	c.closes.Add(1)
	return c.err
}

func (c *closeCountingMCPClient) Alive() bool { return c.alive.Load() }

func TestCloseAllMCPServersClosesRegisteredAndClears(t *testing.T) {
	closeErr := errors.New("close boom")
	c1 := newCloseCountingMCPClient(nil)
	c2 := newCloseCountingMCPClient(closeErr)
	_, _ = registerMCPServer("closeall-a", "k1", c1, trackingListTools)
	_, _ = registerMCPServer("closeall-b", "k1", c2, trackingListTools)
	t.Cleanup(func() { _ = CloseAllMCPServers() })

	err := CloseAllMCPServers()
	if !errors.Is(err, closeErr) {
		t.Fatalf("CloseAllMCPServers err = %v, want the client close error", err)
	}
	if c1.closes.Load() != 1 || c2.closes.Load() != 1 {
		t.Fatalf("closes = %d/%d, want 1/1", c1.closes.Load(), c2.closes.Load())
	}
	if _, ok := lookupMCPServer("closeall-a", "k1"); ok {
		t.Fatal("registry still holds closeall-a after CloseAll")
	}
	if _, ok := lookupMCPServer("closeall-b", "k1"); ok {
		t.Fatal("registry still holds closeall-b after CloseAll")
	}
	// Idempotent: a second call closes nothing and succeeds.
	if err := CloseAllMCPServers(); err != nil {
		t.Fatalf("second CloseAllMCPServers err = %v, want nil", err)
	}
	if c1.closes.Load() != 1 || c2.closes.Load() != 1 {
		t.Fatalf("second call re-closed clients: %d/%d closes", c1.closes.Load(), c2.closes.Load())
	}
}

func TestCloseAllMCPServersKillsHelperChild(t *testing.T) {
	name := "closeall-child"
	cleanupMCPDedupeServer(t, name)
	pidfile := t.TempDir() + "/pids.txt"

	loadDedupeHelperTools(t, name, pidfile, "a")
	pids := readDedupePIDs(t, pidfile)
	if len(pids) != 1 {
		t.Fatalf("spawned %d helper children, want 1", len(pids))
	}
	if runtime.GOOS != "windows" && !dedupeProcessAlive(pids[0]) {
		t.Fatalf("helper child %d not alive before CloseAll", pids[0])
	}

	if err := CloseAllMCPServers(); err != nil {
		t.Fatalf("CloseAllMCPServers: %v", err)
	}
	if _, ok := getMCPServer(name); ok {
		t.Fatal("registry still holds a server after CloseAll")
	}
	if runtime.GOOS != "windows" {
		if !waitForDedupeCondition(3*time.Second, func() bool {
			return !dedupeProcessAlive(pids[0])
		}) {
			t.Fatalf("helper child %d still alive after CloseAll", pids[0])
		}
	}
}
