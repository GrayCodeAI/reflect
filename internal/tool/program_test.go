package tool

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const invokeStep = "\x41\x20\x41\x08\x28\x02\x00\x10\x02\x21\x00" + // size = call(32, nread)
	"\x41\x04\x41\x80\x20\x20\x00\x10\x03\x36\x02\x00" // iovec.len = read_result(4096, size)

// invokeGuest assembles a wasm32 module entirely in memory. Its only imports
// are WASI stdin/stdout and the two Reflect host functions. A single normal
// call produces the shared testdata/program/invoke.b64 fixture.
func invokeGuest(steps string) string {
	const prefix = "\x00asm\x01\x00\x00\x00" +
		// Types: (i32,i32,i32,i32)->i32, (i32,i32)->i32, ()->().
		"\x01\x12\x03\x60\x04\x7f\x7f\x7f\x7f\x01\x7f\x60\x02\x7f\x7f\x01\x7f\x60\x00\x00" +
		"\x02\x69\x04" + // four function imports in index order
		"\x16wasi_snapshot_preview1\x07fd_read\x00\x00" +
		"\x16wasi_snapshot_preview1\x08fd_write\x00\x00" +
		"\x07reflect\x04call\x00\x01" +
		"\x07reflect\x0bread_result\x00\x01" +
		"\x03\x02\x01\x02" + // one defined function, type ()->()
		"\x05\x03\x01\x00\x01" + // one page of linear memory
		"\x07\x13\x02\x06memory\x02\x00\x06_start\x00\x04"
	const readStdin = "\x01\x01\x7f" + // one i32 local, response size
		"\x41\x00\x41\x20\x36\x02\x00" + // iovec.buf = 32
		"\x41\x04\x41\x80\x10\x36\x02\x00" + // iovec.len = 2048
		"\x41\x00\x41\x00\x41\x01\x41\x08\x10\x00\x1a" // fd_read(stdin, &iovec, 1, &nread)

	const writeStdout = "\x41\x00\x41\x80\x20\x36\x02\x00" + // iovec.buf = 4096
		"\x41\x01\x41\x00\x41\x01\x41\x08\x10\x01\x1a" // fd_write(stdout, &iovec, 1, &nwritten)
	body := readStdin + steps + writeStdout + "\x0b"
	code := binary.AppendUvarint([]byte{1}, uint64(len(body)))
	code = append(code, body...)
	module := binary.AppendUvarint([]byte(prefix+"\x0a"), uint64(len(code)))
	module = append(module, code...)
	return base64.StdEncoding.EncodeToString(module)
}

func programInput(t *testing.T, module string, request any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(map[string]any{"module": module, "input": request})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRunCodeGuestForwardsToolResult(t *testing.T) {
	fixture, err := os.ReadFile("../../testdata/program/invoke.b64")
	if err != nil {
		t.Fatal(err)
	}
	module := strings.TrimSpace(string(fixture))
	if module != invokeGuest(invokeStep) {
		t.Fatal("invoke.b64 differs from its instruction listing")
	}
	request := map[string]any{"name": "Read", "arguments": map[string]any{"path": "notes.txt"}}
	for _, tc := range []struct {
		name   string
		output string
		failed bool
	}{
		{"success", "line one\n\"two\" & 三", false},
		{"denial", "permission denied", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(ctx context.Context, name string, args map[string]any) (string, bool) {
				calls++
				if name != "Read" || len(args) != 1 || args["path"] != "notes.txt" {
					t.Fatalf("unexpected invocation %q %#v", name, args)
				}
				return tc.output, tc.failed
			}}
			value, err := p.Execute(t.Context(), programInput(t, module, request))
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Output string
				Failed *bool
			}
			if err := json.Unmarshal([]byte(value), &reply); err != nil || reply.Output != tc.output ||
				reply.Failed == nil || *reply.Failed != tc.failed || calls != 1 {
				t.Fatalf("unexpected returned bytes %q after %d calls (%v)", value, calls, err)
			}
			if p.RetryPolicy().MaxRetries != 0 {
				t.Fatal("a partially completed program must not replay its tools")
			}
		})
	}
}

func TestRunCodeRejectsInvalidOrUnboundRequest(t *testing.T) {
	p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
		t.Fatal("dispatched an invalid or unbound request")
		return "", true
	}}
	for _, req := range []any{
		map[string]any{"name": "Write", "arguments": map[string]any{}},
		map[string]any{"name": "read", "arguments": map[string]any{}},
		map[string]any{"name": "Read", "arguments": "unexpected"},
		map[string]any{"name": "Read"},
		"not a call object",
	} {
		output, err := p.Execute(t.Context(), programInput(t, invokeGuest(invokeStep), req))
		if err == nil || !strings.Contains(err.Error(), "invalid or unbound tool") || output != "" {
			t.Fatalf("accepted invalid request %#v: %q, %v", req, output, err)
		}
	}
}

func TestRunCodeCannotDispatchAfterAnUnboundCall(t *testing.T) {
	// The second call changes "read" to the bound primary name "Read".
	// A guest must not recover from the first invalid call and dispatch it.
	const uppercaseName = "\x41\x29\x41\xd2\x00\x3a\x00\x00" // i32.store8(41, 'R')
	req := json.RawMessage(`{"name":"read","arguments":{}}`)
	calls := 0
	p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 2, Call: func(context.Context, string, map[string]any) (string, bool) {
		calls++
		return "ran after abort", false
	}}
	output, err := p.Execute(t.Context(), programInput(t, invokeGuest(invokeStep+uppercaseName+invokeStep), req))
	if err == nil || !strings.Contains(err.Error(), "invalid or unbound tool") || calls != 0 || output != "" {
		t.Fatalf("guest continued after unbound call: %d nested executions, %q, %v", calls, output, err)
	}
}

func TestRunCodeAbortsAtCallLimit(t *testing.T) {
	req := map[string]any{"name": "Read", "arguments": map[string]any{}}
	calls := 0
	p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
		calls++
		return "executed", false
	}}
	output, err := p.Execute(t.Context(), programInput(t, invokeGuest(invokeStep+invokeStep), req))
	if err == nil || !strings.Contains(err.Error(), "call limit") || output != "" || calls != 1 {
		t.Fatalf("two calls with budget one: %q, %v, %d executed", output, err, calls)
	}
}

func TestRunCodeStopsSpinningGuest(t *testing.T) {
	for _, name := range []string{"cancel", "deadline"} {
		t.Run(name, func(t *testing.T) {
			req := map[string]any{"name": "Read", "arguments": map[string]any{}}
			input := programInput(t, invokeGuest(invokeStep+"\x03\x40\x0c\x00\x0b"), req)
			started := make(chan struct{})
			p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
				close(started)
				return "", false
			}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := context.Canceled
			if name == "deadline" {
				var expire context.CancelFunc
				ctx, expire = context.WithTimeout(ctx, 500*time.Millisecond)
				defer expire()
				want = context.DeadlineExceeded
			}
			done := make(chan error, 1)
			go func() {
				_, err := p.Execute(ctx, input)
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("guest exited before reaching its loop: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("guest did not start")
			}
			if name == "cancel" {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("guest termination: %v, want %v", err, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("guest did not stop")
			}
		})
	}
}

func TestRunCodeRequiresCommandEntryPoint(t *testing.T) {
	p := RunCodeTool{MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
		t.Fatal("unexpected dispatch")
		return "", true
	}}
	module := base64.StdEncoding.EncodeToString([]byte("\x00asm\x01\x00\x00\x00"))
	if _, err := p.Execute(t.Context(), programInput(t, module, nil)); err == nil || !strings.Contains(err.Error(), "_start") {
		t.Fatalf("module without command entry point returned %v", err)
	}
}

func TestRunCodeEnforcesMaxCallsAcrossNestedDispatch(t *testing.T) {
	// Two nested calls, MaxCalls=1: the second must abort without dispatch.
	calls := 0
	p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
		calls++
		return "first", false
	}}
	// invokeStep twice: guest reads stdin twice, calling call() twice.
	req := map[string]any{"name": "Read", "arguments": map[string]any{}}
	_, err := p.Execute(t.Context(), programInput(t, invokeGuest(invokeStep+invokeStep), req))
	if err == nil || !strings.Contains(err.Error(), "nested tool call limit") {
		t.Fatalf("expected nested call limit error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want exactly 1 (second call must abort before dispatch)", calls)
	}
}

func TestRunCodeRejectsOversizedOutput(t *testing.T) {
	p := RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1, Call: func(context.Context, string, map[string]any) (string, bool) {
		return strings.Repeat("x", 1<<20+1), false // >1 MiB nested result
	}}
	req := map[string]any{"name": "Read", "arguments": map[string]any{}}
	_, err := p.Execute(t.Context(), programInput(t, invokeGuest(invokeStep), req))
	if err == nil || !strings.Contains(err.Error(), "nested tool result") {
		t.Fatalf("expected oversized nested result error, got %v", err)
	}
}

func TestRunCodeRequiresDispatcherAndMaxCalls(t *testing.T) {
	if _, err := (RunCodeTool{Tools: []string{"Read"}, MaxCalls: 1}).Execute(t.Context(), programInput(t, invokeGuest(invokeStep), map[string]any{})); err == nil {
		t.Fatal("expected error when Call is nil")
	}
	if _, err := (RunCodeTool{Tools: []string{"Read"}, MaxCalls: 0, Call: func(context.Context, string, map[string]any) (string, bool) { return "", false }}).Execute(t.Context(), programInput(t, invokeGuest(invokeStep), map[string]any{})); err == nil {
		t.Fatal("expected error when MaxCalls < 1")
	}
}
