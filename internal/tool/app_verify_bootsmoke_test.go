package tool

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const bootsmokeServerPy = `
import sys
from http.server import HTTPServer, BaseHTTPRequestHandler

class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = b"hello bootsmoke api_key=should-not-leak"
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args):
        pass

port = int(sys.argv[1])
print("READY-NOW listening", flush=True)
HTTPServer(("127.0.0.1", port), H).serve_forever()
`

func requirePythonSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func portIsClosed(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return true
	}
	_ = conn.Close()
	return false
}

func assertPortClosedSoon(t *testing.T, port int, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if portIsClosed(port) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: server still listening on port %d after smoke (process leak)", what, port)
}

func writeBootsmokeFixture(t *testing.T) (dir, serverPy string) {
	t.Helper()
	dir = t.TempDir()
	serverPy = filepath.Join(dir, "server.py")
	if err := os.WriteFile(serverPy, []byte(bootsmokeServerPy), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, serverPy
}

func writeServicesYAML(t *testing.T, dir, body string) {
	t.Helper()
	svcDir := filepath.Join(dir, ".reflect")
	if err := os.MkdirAll(svcDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "services.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func execSmoke(t *testing.T, dir string, extra string) smokeResult {
	t.Helper()
	input := fmt.Sprintf(`{"action":"smoke","path":%q,"readiness_seconds":15%s}`, dir, extra)
	out, err := AppVerifyTool{}.Execute(testCtx(), json.RawMessage(input))
	if err != nil {
		t.Fatalf("Execute smoke: %v (out=%s)", err, out)
	}
	var res smokeResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode smoke result %q: %v", out, err)
	}
	return res
}

func TestAppVerifyBootsmokeSuccessKillsServerAndWritesEvidence(t *testing.T) {
	requirePythonSh(t)
	port := freePort(t)
	dir, serverPy := writeBootsmokeFixture(t)
	writeServicesYAML(t, dir, fmt.Sprintf(`
services:
  - name: api
    command: ["python3", %q, "%d"]
    readiness_url: "http://127.0.0.1:%d/health"
`, serverPy, port, port))

	res := execSmoke(t, dir, "")
	if res.Status != "passed" {
		t.Fatalf("status = %q error %q", res.Status, res.Error)
	}
	if res.Service != "api" || res.HTTPStatus != 200 {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(res.ResponseSnippet, "hello bootsmoke") {
		t.Fatalf("snippet = %q", res.ResponseSnippet)
	}
	if strings.Contains(res.ResponseSnippet, "should-not-leak") {
		t.Fatalf("snippet leaked a secret: %q", res.ResponseSnippet)
	}
	if res.EvidencePath == "" {
		t.Fatal("evidence_path empty")
	}
	evData, err := os.ReadFile(filepath.Join(dir, res.EvidencePath))
	if err != nil {
		t.Fatalf("evidence artifact: %v", err)
	}
	var ev bootsmokeEvidence
	if err := json.Unmarshal(evData, &ev); err != nil {
		t.Fatalf("decode evidence: %v", err)
	}
	if ev.Status != "passed" || ev.HTTPStatus != 200 || ev.LatencyMS < 0 {
		t.Fatalf("evidence = %+v", ev)
	}
	if strings.Contains(ev.ResponseSnippet, "should-not-leak") {
		t.Fatalf("evidence snippet leaked a secret: %q", ev.ResponseSnippet)
	}
	// Leak check: the server must be dead after a successful smoke.
	assertPortClosedSoon(t, port, "success path")
}

func TestAppVerifyBootsmokeTimeoutFailureKillsProcessGroup(t *testing.T) {
	requirePythonSh(t)
	port := freePort(t)
	deadPort := freePort(t)
	// Server runs as a grandchild of sh ("... & wait"): killing only the
	// direct child (sh) would orphan python holding the port. The process
	// group kill must reap both.
	dir, serverPy := writeBootsmokeFixture(t)
	shellCmd := fmt.Sprintf("python3 %s %d & wait", serverPy, port)
	writeServicesYAML(t, dir, fmt.Sprintf(`
services:
  - name: api
    command: ["sh", "-c", %q]
    readiness_url: "http://127.0.0.1:%d/health"
`, shellCmd, deadPort))

	// execSmoke's input places readiness_seconds twice when extra is
	// passed; Go's JSON decoding is last-wins, so the 2s value applies.
	res := execSmoke(t, dir, `,"readiness_seconds":2`)
	if res.Status != "failed" {
		t.Fatalf("status = %q, want failed (readiness targets a dead port)", res.Status)
	}
	if !strings.Contains(res.Error, "readiness") {
		t.Fatalf("error = %q", res.Error)
	}
	// Leak check on the FAILURE path, including the grandchild server.
	assertPortClosedSoon(t, port, "timeout failure path")
}

func TestAppVerifyBootsmokeLogLineReadiness(t *testing.T) {
	requirePythonSh(t)
	port := freePort(t)
	dir, serverPy := writeBootsmokeFixture(t)
	writeServicesYAML(t, dir, fmt.Sprintf(`
services:
  - name: api
    command: ["python3", %q, "%d"]
    readiness_log: "READY-NOW"
`, serverPy, port))

	res := execSmoke(t, dir, "")
	if res.Status != "passed" {
		t.Fatalf("status = %q error %q", res.Status, res.Error)
	}
	if res.Target != "" {
		t.Fatalf("log-only smoke must have no HTTP target, got %q", res.Target)
	}
	assertPortClosedSoon(t, port, "log-line path")
}

func TestAppVerifyBootsmokeEarlyExitFailsFast(t *testing.T) {
	requirePythonSh(t)
	deadPort := freePort(t)
	dir, _ := writeBootsmokeFixture(t)
	writeServicesYAML(t, dir, fmt.Sprintf(`
services:
  - name: api
    command: ["python3", "-c", "import sys; sys.exit(3)"]
    readiness_url: "http://127.0.0.1:%d/"
`, deadPort))

	start := time.Now()
	res := execSmoke(t, dir, "")
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("early-exit smoke took %v; must fail fast, not wait out readiness", elapsed)
	}
	if res.Status != "failed" || !strings.Contains(res.Error, "code 3") {
		t.Fatalf("res = %+v", res)
	}
}

func TestAppVerifyBootsmokeBuildFailureNeverStarts(t *testing.T) {
	requirePythonSh(t)
	port := freePort(t)
	dir, serverPy := writeBootsmokeFixture(t)
	writeServicesYAML(t, dir, fmt.Sprintf(`
services:
  - name: api
    build_command: ["python3", "-c", "import sys; sys.exit(2)"]
    command: ["python3", %q, "%d"]
    readiness_url: "http://127.0.0.1:%d/health"
`, serverPy, port, port))

	res := execSmoke(t, dir, "")
	if res.Status != "failed" || !strings.Contains(res.Error, "build failed") {
		t.Fatalf("res = %+v", res)
	}
	if !portIsClosed(port) {
		t.Fatalf("server must never start when build fails (port %d open)", port)
	}
}
