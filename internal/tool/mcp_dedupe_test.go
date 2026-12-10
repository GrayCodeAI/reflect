package tool

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mcp"
)

// --- stdio helper process ---------------------------------------------------
//
// TestMCPDedupeHelperProcess re-executes the test binary as a stdio MCP
// server (the internal/mcp lifetime-fixture pattern). On startup it
// appends its PID to the file named by LC_MCP_DEDUPE_PIDFILE so tests
// can count spawned children and probe which ones are still alive. The
// LC_ prefix matters: Connect sanitizes the child env to the extension
// allowlist, which passes LC_* but drops REFLECT_*.

func TestMCPDedupeHelperProcess(t *testing.T) {
	if os.Getenv("LC_MCP_DEDUPE_HELPER") != "1" {
		return
	}
	if pidfile := os.Getenv("LC_MCP_DEDUPE_PIDFILE"); pidfile != "" {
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
			result = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "serverInfo": map[string]string{"name": "dedupe-fixture", "version": "1"}}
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

func mcpDedupeEnv(pidfile, tag string) MCPToolOptions {
	return MCPToolOptions{Env: map[string]string{
		"LC_MCP_DEDUPE_HELPER":  "1",
		"LC_MCP_DEDUPE_PIDFILE": pidfile,
		"LC_MCP_DEDUPE_TAG":     tag,
	}}
}

func loadDedupeHelperTools(t *testing.T, name, pidfile, tag string) []Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tools, err := LoadMCPToolsWithOptions(ctx, name, os.Args[0], mcpDedupeEnv(pidfile, tag), "-test.run=^TestMCPDedupeHelperProcess$")
	if err != nil {
		t.Fatalf("LoadMCPToolsWithOptions(%s): %v", name, err)
	}
	if len(tools) != 1 {
		t.Fatalf("LoadMCPToolsWithOptions(%s): got %d tools, want 1", name, len(tools))
	}
	return tools
}

// cleanupMCPDedupeServer closes and evicts name's registered server so
// no helper child outlives the test.
func cleanupMCPDedupeServer(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		if client, ok := getMCPServer(name); ok {
			evictMCPServer(name, client)
			_ = client.Close()
		}
	})
}

func readDedupePIDs(t *testing.T, pidfile string) []int {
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

func dedupeProcessAlive(pid int) bool {
	if runtime.GOOS == "windows" {
		// Signal(0) is not a liveness probe on Windows; the pointer
		// identity assertions still run there.
		return true
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

func waitForDedupeCondition(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func TestMCPDoubleLoadReusesSingleChild(t *testing.T) {
	name := "dedupe-seq"
	cleanupMCPDedupeServer(t, name)
	pidfile := filepath.Join(t.TempDir(), "pids.txt")

	first := loadDedupeHelperTools(t, name, pidfile, "a")
	second := loadDedupeHelperTools(t, name, pidfile, "a")

	s1 := first[0].(*MCPTool).server
	s2 := second[0].(*MCPTool).server
	if s1 != s2 {
		t.Fatalf("double load bound different servers (%p vs %p), want one shared connection", s1, s2)
	}
	// The fast path must not even spawn a second child.
	pids := readDedupePIDs(t, pidfile)
	if len(pids) != 1 {
		t.Fatalf("spawned %d helper children, want exactly 1 (pids %v)", len(pids), pids)
	}
	if runtime.GOOS != "windows" && !dedupeProcessAlive(pids[0]) {
		t.Fatalf("the single helper child %d is not alive", pids[0])
	}
	// The reused connection still serves calls.
	out, err := second[0].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || out != "alive" {
		t.Fatalf("reused tool call = %q, %v; want alive", out, err)
	}
}

func TestMCPConcurrentLoadsSingleWinner(t *testing.T) {
	name := "dedupe-conc"
	cleanupMCPDedupeServer(t, name)
	pidfile := filepath.Join(t.TempDir(), "pids.txt")

	const n = 4
	var wg sync.WaitGroup
	servers := make([]mcpClient, n)
	errs := make([]error, n)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			tools, err := LoadMCPToolsWithOptions(ctx, name, os.Args[0], mcpDedupeEnv(pidfile, "a"), "-test.run=^TestMCPDedupeHelperProcess$")
			errs[i] = err
			if err == nil && len(tools) == 1 {
				servers[i] = tools[0].(*MCPTool).server
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent load %d: %v", i, err)
		}
		if servers[i] == nil {
			t.Fatalf("concurrent load %d returned no server", i)
		}
		if servers[i] != servers[0] {
			t.Fatalf("concurrent loads bound different servers (%p vs %p)", servers[0], servers[i])
		}
	}
	// Losing duplicates are closed inside Load before it returns;
	// poll briefly for the process exits to land.
	if !waitForDedupeCondition(3*time.Second, func() bool {
		live := 0
		for _, pid := range readDedupePIDsQuiet(pidfile) {
			if dedupeProcessAlive(pid) {
				live++
			}
		}
		return live == 1
	}) {
		t.Fatalf("concurrent loads left != 1 live helper children (pids %v)", readDedupePIDs(t, pidfile))
	}
	if registered, ok := getMCPServer(name); !ok || registered != servers[0] {
		t.Fatalf("registered server %v does not match the bound winner %p", registered, servers[0])
	}
}

func readDedupePIDsQuiet(pidfile string) []int {
	data, err := os.ReadFile(pidfile)
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(line); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func TestMCPReplaceClosesSupersededServer(t *testing.T) {
	name := "dedupe-replace"
	cleanupMCPDedupeServer(t, name)
	pidfile := filepath.Join(t.TempDir(), "pids.txt")

	first := loadDedupeHelperTools(t, name, pidfile, "a")
	s1 := first[0].(*MCPTool).server
	pidsAfterFirst := readDedupePIDs(t, pidfile)
	if len(pidsAfterFirst) != 1 {
		t.Fatalf("first load spawned %d children, want 1", len(pidsAfterFirst))
	}

	// Same name and command, different env identity: newest wins and
	// the superseded child must be closed (process exit probe).
	second := loadDedupeHelperTools(t, name, pidfile, "b")
	s2 := second[0].(*MCPTool).server
	if s1 == s2 {
		t.Fatal("replaced load still bound to the superseded server")
	}
	if runtime.GOOS != "windows" {
		if !waitForDedupeCondition(3*time.Second, func() bool {
			return !dedupeProcessAlive(pidsAfterFirst[0])
		}) {
			t.Fatalf("superseded helper child %d still alive after replace", pidsAfterFirst[0])
		}
	}
	pids := readDedupePIDs(t, pidfile)
	if len(pids) != 2 {
		t.Fatalf("pidfile has %d entries, want 2 (one per distinct identity)", len(pids))
	}
	if registered, _ := getMCPServer(name); registered != s2 {
		t.Fatalf("registered server is not the winning replacement")
	}
}

// --- register/lookup unit semantics with tracking fakes ---------------------

type trackingMCPClient struct {
	closed atomic.Bool
	alive  atomic.Bool
}

func newTrackingMCPClient() *trackingMCPClient {
	c := &trackingMCPClient{}
	c.alive.Store(true)
	return c
}

func (c *trackingMCPClient) CallTool(context.Context, string, map[string]interface{}) (string, error) {
	return "ok", nil
}

func (c *trackingMCPClient) Close() error {
	c.closed.Store(true)
	return nil
}

func (c *trackingMCPClient) Alive() bool { return c.alive.Load() }

func trackingListTools(context.Context) ([]mcp.Tool, error) {
	return []mcp.Tool{{Name: "echo"}}, nil
}

func TestMCPRegisterReuseReplaceAndDeadSemantics(t *testing.T) {
	name := "dedupe-unit"
	t.Cleanup(func() {
		if entry, ok := lookupMCPServer(name, "k2"); ok {
			evictMCPServer(name, entry.client)
		}
	})

	c1 := newTrackingMCPClient()
	winner, superseded := registerMCPServer(name, "k1", c1, trackingListTools)
	if winner.client != c1 || superseded != nil {
		t.Fatalf("first register: winner=%p superseded=%v, want c1/nil", winner.client, superseded)
	}

	// Same identity: existing kept, newcomer is the one to close.
	c2 := newTrackingMCPClient()
	winner, superseded = registerMCPServer(name, "k1", c2, trackingListTools)
	if winner.client != c1 {
		t.Fatal("same-identity register did not keep the existing server")
	}
	if superseded != c2 {
		t.Fatal("same-identity register must return the new duplicate for closing")
	}
	_ = superseded.Close()
	if !c2.closed.Load() || c1.closed.Load() {
		t.Fatalf("after duplicate close: c2.closed=%v c1.closed=%v, want true/false", c2.closed.Load(), c1.closed.Load())
	}

	// Different identity: newest replaces, old is the one to close.
	c3 := newTrackingMCPClient()
	winner, superseded = registerMCPServer(name, "k2", c3, trackingListTools)
	if winner.client != c3 || superseded != c1 {
		t.Fatalf("replace register: winner=%p superseded=%v, want c3/c1", winner.client, superseded)
	}
	_ = superseded.Close()
	if !c1.closed.Load() {
		t.Fatal("superseded server was not closed by the caller contract")
	}
	if entry, ok := lookupMCPServer(name, "k2"); !ok || entry.client != c3 {
		t.Fatal("lookup by winning identity should hit c3")
	}
	if _, ok := lookupMCPServer(name, "k1"); ok {
		t.Fatal("lookup by superseded identity must miss")
	}

	// Dead existing entry with the same identity is replaced, not reused.
	c3.alive.Store(false)
	if _, ok := lookupMCPServer(name, "k2"); ok {
		t.Fatal("lookup must miss a dead entry")
	}
	c4 := newTrackingMCPClient()
	winner, superseded = registerMCPServer(name, "k2", c4, trackingListTools)
	if winner.client != c4 || superseded != c3 {
		t.Fatalf("dead-replace register: winner=%p superseded=%v, want c4/c3", winner.client, superseded)
	}
}

// --- remote twin --------------------------------------------------------------

func TestMCPLoadRemoteDoubleLoadReusesConnection(t *testing.T) {
	name := "remote-dedupe"
	cleanupMCPDedupeServer(t, name)

	var initCount, listCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		var result string
		switch req.Method {
		case "initialize":
			initCount.Add(1)
			result = `{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"remote-fixture","version":"1"}}`
		case "tools/list":
			listCount.Add(1)
			result = `{"tools":[{"name":"echo","description":"echoes","inputSchema":{"type":"object"}}]}`
		default:
			result = `{}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":`+result+`}`)
	}))
	defer srv.Close()

	headers := map[string]string{"X-Test": "1"}
	load := func() []Tool {
		tools, err := LoadRemoteMCPToolsWithOptions(context.Background(), name, "http", srv.URL, headers, MCPToolOptions{})
		if err != nil {
			t.Fatalf("LoadRemoteMCPToolsWithOptions: %v", err)
		}
		if len(tools) != 1 {
			t.Fatalf("remote load returned %d tools, want 1", len(tools))
		}
		return tools
	}

	first := load()
	second := load()
	if first[0].(*MCPTool).server != second[0].(*MCPTool).server {
		t.Fatal("remote double load bound different servers, want one shared connection")
	}
	if got := initCount.Load(); got != 1 {
		t.Fatalf("remote server saw %d initialize calls, want 1 (second load must reuse)", got)
	}
	if got := listCount.Load(); got != 2 {
		t.Fatalf("remote server saw %d tools/list calls, want 2 (each load lists on the winner)", got)
	}
}
