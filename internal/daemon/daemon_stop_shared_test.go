package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/lsp"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// --- stdio MCP helper process -------------------------------------------------
//
// TestDaemonStopMCPHelperProcess re-executes the daemon test binary as a
// stdio MCP server (the internal/tool dedupe-fixture pattern, replicated
// here because that harness is private to the tool package). It appends
// its PID to the LC_DAEMON_STOP_PIDFILE file on startup. The LC_ prefix
// matters: MCP connect sanitizes the child env to an allowlist that
// passes LC_*.

func TestDaemonStopMCPHelperProcess(t *testing.T) {
	if os.Getenv("LC_DAEMON_STOP_HELPER") != "1" {
		return
	}
	if pidfile := os.Getenv("LC_DAEMON_STOP_PIDFILE"); pidfile != "" {
		f, err := os.OpenFile(pidfile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
			_ = f.Sync()
			_ = f.Close()
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		var result any = map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "serverInfo": map[string]string{"name": "daemon-stop-fixture", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "echoes", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "alive"}}}
		}
		if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			os.Exit(2)
		}
	}
	os.Exit(0)
}

func daemonStopPIDs(t *testing.T, pidfile string) []int {
	t.Helper()
	data, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("read pidfile: %v", err)
	}
	var pids []int
	for _, line := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("bad pid line %q: %v", line, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func daemonStopPIDAlive(pid int) bool {
	if runtime.GOOS == "windows" {
		return true // Signal(0) is not a liveness probe on Windows.
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// daemon Stop owns the process-wide shared caches (improve8-A): it must
// close shared MCP children and shared LSP managers, and the next load
// after a restart must reconnect with fresh children/managers.
func TestDaemonStopClosesSharedCaches(t *testing.T) {
	t.Cleanup(func() {
		_ = tool.CloseAllMCPServers()
		_ = lsp.CloseSharedManagers()
	})

	lspDir := t.TempDir()
	mgr := lsp.SharedManagerFromProject(lspDir)

	pidfile := filepath.Join(t.TempDir(), "pids.txt")
	loadTools := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		tools, err := tool.LoadMCPToolsWithOptions(ctx, "daemon-stop-shared", os.Args[0], tool.MCPToolOptions{Env: map[string]string{
			"LC_DAEMON_STOP_HELPER":  "1",
			"LC_DAEMON_STOP_PIDFILE": pidfile,
		}}, "-test.run=^TestDaemonStopMCPHelperProcess$")
		if err != nil {
			t.Fatalf("load shared MCP tools: %v", err)
		}
		if len(tools) != 1 {
			t.Fatalf("got %d tools, want 1", len(tools))
		}
	}
	loadTools()
	pids := daemonStopPIDs(t, pidfile)
	if len(pids) != 1 {
		t.Fatalf("spawned %d helper children, want 1 (pids %v)", len(pids), pids)
	}
	if runtime.GOOS != "windows" && !daemonStopPIDAlive(pids[0]) {
		t.Fatalf("helper child %d not alive before Stop", pids[0])
	}

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	_ = startTestDaemon(t, srv)
	if err := srv.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Shared LSP manager closed by Stop.
	err := mgr.Execute(context.Background(), "go", true, func(*lsp.LSPClient) error { return nil })
	if !errors.Is(err, lsp.ErrManagerClosed) {
		t.Fatalf("shared LSP manager after Stop: Execute err = %v, want ErrManagerClosed", err)
	}
	// Shared MCP child dead by Stop.
	if runtime.GOOS != "windows" {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && daemonStopPIDAlive(pids[0]) {
			time.Sleep(10 * time.Millisecond)
		}
		if daemonStopPIDAlive(pids[0]) {
			t.Fatalf("helper child %d still alive after daemon Stop", pids[0])
		}
	}
	// A load after Stop reconnects with a fresh child instead of
	// resurrecting the closed connection.
	loadTools()
	pids = daemonStopPIDs(t, pidfile)
	if len(pids) != 2 {
		t.Fatalf("after Stop+reload pidfile has %d entries, want 2 (pids %v)", len(pids), pids)
	}
	if pids[1] == pids[0] {
		t.Fatal("reload after Stop reused the closed helper child")
	}
	if runtime.GOOS != "windows" && !daemonStopPIDAlive(pids[1]) {
		t.Fatalf("reloaded helper child %d not alive", pids[1])
	}
}
