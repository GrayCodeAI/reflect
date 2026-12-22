package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFlakyServerProcess is the language server of the tests below: the test
// binary runs itself, and REFLECT_FLAKY_LSP names what goes wrong. Hover
// answers with the server's process ID.
func TestFlakyServerProcess(t *testing.T) {
	mode := os.Getenv("REFLECT_FLAKY_LSP")
	switch mode {
	case "":
		return
	case "cannot start": // like rustup's rust-analyzer without the component
		os.Exit(1)
	}
	send := func(msg map[string]any) {
		msg["jsonrpc"] = "2.0"
		data, _ := json.Marshal(msg)
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(data), data)
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		body, ok := readFakeFormatFrame(reader)
		if !ok {
			os.Exit(0)
		}
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		switch req.Method {
		case "initialize":
			send(map[string]any{"id": req.ID, "result": map[string]any{"capabilities": map[string]any{}}})
		case "textDocument/hover":
			if mode == "crashes once" {
				marker := os.Getenv("REFLECT_FLAKY_LSP_MARKER")
				if _, err := os.Stat(marker); err != nil {
					_ = os.WriteFile(marker, nil, 0o600)
					os.Exit(3)
				}
			}
			if mode == "asks back" {
				send(map[string]any{"id": req.ID, "method": "window/showMessageRequest", "params": map[string]any{"type": 3, "message": "reload?"}})
				if _, ok := readFakeFormatFrame(reader); !ok { // it waits for its own answer first
					os.Exit(0)
				}
			}
			send(map[string]any{"id": req.ID, "result": map[string]any{"contents": strconv.Itoa(os.Getpid())}})
		case "textDocument/diagnostic":
			if mode == "no pull diagnostics" {
				send(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "Unhandled method textDocument/diagnostic"}})
				continue
			}
			send(map[string]any{"id": req.ID, "result": map[string]any{"kind": "full", "items": []any{
				map[string]any{"range": Range{}, "severity": 1, "code": 2304, "source": "ts", "message": "Cannot find name 'foo'."},
			}}})
		}
	}
}

func flakyManager(t *testing.T, mode string) *LSPManager {
	t.Helper()
	mgr := NewManager(&LSPConfig{Servers: map[string]ServerConfig{
		"go": {
			Command:    os.Args[0],
			Args:       []string{"-test.run=^TestFlakyServerProcess$"},
			Extensions: []string{".go"},
			Env: map[string]string{
				"REFLECT_FLAKY_LSP":        mode,
				"REFLECT_FLAKY_LSP_MARKER": filepath.Join(t.TempDir(), "crashed"),
			},
		},
	}})
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

// serverPID makes one call the way a tool does: with a context of its own that
// is cancelled as soon as the call returns.
func serverPID(mgr *LSPManager, readOnly bool) (pid string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = mgr.Execute(ctx, "go", readOnly, func(client *LSPClient) error {
		hover, err := client.Hover(ctx, "file:///a.go", 0, 0)
		if err != nil {
			return err
		}
		if hover == nil {
			return errors.New("the server's answer was lost")
		}
		pid = hover.Contents
		return nil
	})
	return pid, err
}

// A server ends with the context of the call that started it. The next call
// needs a new one, also when it follows at once and is not read-only (rename,
// format).
func TestNextCallReplacesAServerThatEnded(t *testing.T) {
	mgr := flakyManager(t, "none")
	for call, pause := range []time.Duration{0, 0, 300 * time.Millisecond, 0} {
		time.Sleep(pause)
		if _, err := serverPID(mgr, false); err != nil {
			t.Fatalf("call %d, %s after the one before: %v", call+1, pause, err)
		}
	}
}

func TestServerCrashEndsTheCallAndIsReplaced(t *testing.T) {
	for name, readOnly := range map[string]bool{"read-only call is retried": true, "other calls fail once": false} {
		t.Run(name, func(t *testing.T) {
			mgr := flakyManager(t, "crashes once")
			start := time.Now()
			_, err := serverPID(mgr, readOnly)
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the call waited %s for a server that had crashed", time.Since(start).Round(time.Second))
			}
			if readOnly != (err == nil) {
				t.Fatalf("call during the crash: err = %v", err)
			}
			if _, err := serverPID(mgr, false); err != nil {
				t.Fatalf("the crashed server was not replaced: %v", err)
			}
		})
	}
}

func TestServerThatCannotStartFailsAtOnce(t *testing.T) {
	start := time.Now()
	_, err := serverPID(flakyManager(t, "cannot start"), true)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v after %s", err, time.Since(start).Round(time.Second))
	}
}

func diagnosticsFrom(t *testing.T, mode string) ([]Diagnostic, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var items []Diagnostic
	err := flakyManager(t, mode).Execute(ctx, "go", true, func(client *LSPClient) (err error) {
		items, err = client.Diagnostics(ctx, "file:///a.go")
		return err
	})
	return items, err
}

// "No diagnostics" tells the agent that the file is fine, so it may only come
// from a server that said so.
func TestServerErrorIsNotNoDiagnostics(t *testing.T) {
	items, err := diagnosticsFrom(t, "no pull diagnostics")
	if err == nil {
		t.Fatalf("a refused request was reported as %d diagnostics", len(items))
	}
	if !strings.Contains(err.Error(), "Unhandled method") {
		t.Errorf("the server's reason is missing: %v", err)
	}
}

func TestNumericDiagnosticCodes(t *testing.T) {
	items, err := diagnosticsFrom(t, "none")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Code != "2304" || !strings.Contains(items[0].Message, "Cannot find name") {
		t.Fatalf("diagnostics = %+v, want the error with code 2304", items)
	}
}

// Both sides number their requests from 1, so IDs of the two meet.
func TestServerRequestIsNotTakenForAnAnswer(t *testing.T) {
	if _, err := serverPID(flakyManager(t, "asks back"), false); err != nil {
		t.Fatal(err)
	}
}
