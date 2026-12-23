package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// connectFaulty starts the server below through a shell, as npx does.
func connectFaulty(t *testing.T) *Server {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	t.Setenv("LC_MCP_TEST_CHILD", "faulty")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server, err := Connect(ctx, "faulty", "sh", "-c", `"$0" -test.run='^TestMCPStdioFaultHelper$'; exit`, os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return server
}

// TestMCPStdioFaultHelper is a server that misbehaves in the way the name of
// the called tool says.
func TestMCPStdioFaultHelper(t *testing.T) {
	if os.Getenv("LC_MCP_TEST_CHILD") != "faulty" {
		return
	}
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			time.Sleep(time.Minute) // does not notice that its client is gone
			os.Exit(0)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Name      string `json:"name"`
				Arguments struct {
					Size int `json:"size"`
				} `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 {
			continue
		}
		var text string
		switch req.Params.Name {
		case "pid":
			text = strconv.Itoa(os.Getpid())
		case "large":
			text = strings.Repeat("x", req.Params.Arguments.Size)
		case "ping":
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"method":"ping"}`+"\n", req.ID)
			answer, _ := in.ReadBytes('\n')
			text = strings.TrimSpace(string(answer))
		case "hang":
			time.Sleep(time.Minute)
			os.Exit(0)
		}
		result := map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			os.Exit(2)
		}
	}
}

// A screenshot easily has more than a megabyte.
func TestLargeResult(t *testing.T) {
	server := connectFaulty(t)
	got, err := server.CallTool(t.Context(), "large", map[string]any{"size": 3 << 20})
	if err != nil || len(got) != 3<<20 {
		t.Fatalf("got %d bytes, error = %v", len(got), err)
	}
	if _, err := server.CallTool(t.Context(), "pid", nil); err != nil {
		t.Fatalf("the next call: %v", err)
	}
	if _, err = server.CallTool(t.Context(), "large", map[string]any{"size": maxMCPResponseSize}); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("beyond the limit: error = %v, want one that names the cause", err)
	}
}

func TestCallEndsWhenServerStopsReading(t *testing.T) {
	server := connectFaulty(t)
	call := func(name string, args map[string]any) error {
		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			_, err := server.CallTool(ctx, name, args)
			done <- err
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return nil
		}
	}
	if call("hang", nil) == nil {
		t.Fatal("the hanging call did not end")
	}
	if call("write_file", map[string]any{"text": strings.Repeat("x", 1<<20)}) == nil {
		t.Fatal("a call with more data than a pipe holds did not end at its time limit")
	}
	if call("pid", nil) == nil {
		t.Fatal("the call after it did not end at its time limit")
	}
}

func TestPingOfServerIsAnswered(t *testing.T) {
	server := connectFaulty(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := server.CallTool(ctx, "ping", nil)
	if err != nil {
		t.Fatalf("the server's ping ended our call: %v", err)
	}
	if !strings.Contains(got, `"result":{}`) {
		t.Fatalf("answer to the ping = %s", got)
	}
}

func TestCloseEndsServerStartedByLauncher(t *testing.T) {
	server := connectFaulty(t)
	text, err := server.CallTool(t.Context(), "pid", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Close()
	for range 50 {
		if process.Signal(syscall.Signal(0)) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = process.Kill()
	t.Fatal("the server still runs after Close")
}
