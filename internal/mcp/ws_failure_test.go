package mcp

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// connectFaultyWS connects to a server that misbehaves in the way the name of
// the called tool says.
func connectFaultyWS(t *testing.T) *WSServer {
	t.Helper()
	done := make(chan struct{})
	answer := func(id int, text string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":%q}]}}`, id, text)
	}
	ts := wsTestServerWithTools(t, func(rw *bufio.ReadWriter, id int, tool string) bool {
		switch tool {
		case "echo":
			return srvWriteFrame(rw, wsOpText, []byte(answer(id, "alive"))) == nil
		case "ping":
			if srvWriteFrame(rw, wsOpText, fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%d,"method":"ping"}`, id)) != nil {
				return false
			}
			_, reply, err := srvReadMessage(rw.Reader)
			return err == nil && srvWriteFrame(rw, wsOpText, []byte(answer(id, string(reply)))) == nil
		case "refuse":
			return srvWriteFrame(rw, wsOpText, fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32602,"message":"unknown tool"}}`, id)) == nil
		case "fragments":
			// A control frame may come between the parts of a message.
			first, rest := answer(id, "whole")[:20], answer(id, "whole")[20:]
			_, _ = rw.Write(append([]byte{wsOpText, byte(len(first))}, first...))
			_ = srvWriteFrame(rw, wsOpPing, nil)
			_, _ = rw.Write(append([]byte{0x80 | wsOpContinuation, byte(len(rest))}, rest...))
			return rw.Flush() == nil
		case "huge frame":
			_, _ = rw.Write([]byte{0x80 | wsOpText, 127, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})
			return rw.Flush() == nil
		case "stop reading":
			<-done
		}
		return false
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	server, err := ConnectWS(ctx, "faulty", "ws://"+strings.TrimPrefix(ts.URL, "http://"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(done)
		_ = server.Close()
		ts.Close()
	})
	return server
}

func callWS(t *testing.T, server *WSServer, tool string, limit time.Duration) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	return server.CallTool(ctx, tool, nil)
}

func TestWSPingOfServerIsAnswered(t *testing.T) {
	got, err := callWS(t, connectFaultyWS(t), "ping", 10*time.Second)
	if err != nil || !strings.Contains(got, `"result":{}`) {
		t.Fatalf("answer to the ping = %q, error = %v", got, err)
	}
}

func TestWSMessageInPartsAroundControlFrame(t *testing.T) {
	if got, err := callWS(t, connectFaultyWS(t), "fragments", 5*time.Second); err != nil || got != "whole" {
		t.Fatalf("got %q, error = %v", got, err)
	}
}

func TestWSErrorOfServerIsReported(t *testing.T) {
	if _, err := callWS(t, connectFaultyWS(t), "refuse", 10*time.Second); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("error = %v, want the server's message", err)
	}
}

// Connections are shared, so a dead one must not be handed to the next session.
func TestWSLostConnectionIsNotAlive(t *testing.T) {
	for _, tool := range []string{"disconnect", "huge frame"} {
		t.Run(tool, func(t *testing.T) {
			server := connectFaultyWS(t)
			if _, err := callWS(t, server, tool, 10*time.Second); err == nil {
				t.Fatal("the call succeeded")
			}
			for start := time.Now(); server.Alive(); time.Sleep(10 * time.Millisecond) {
				if time.Since(start) > 5*time.Second {
					t.Fatal("the lost connection still counts as alive")
				}
			}
			start := time.Now()
			if _, err := callWS(t, server, "echo", 10*time.Second); err == nil || time.Since(start) > 5*time.Second {
				t.Fatalf("the next call took %s, error = %v", time.Since(start).Round(time.Second), err)
			}
		})
	}
}

func TestWSCallEndsWhenServerStopsReading(t *testing.T) {
	server := connectFaultyWS(t)
	if _, err := callWS(t, server, "stop reading", 500*time.Millisecond); err == nil {
		t.Fatal("the hanging call succeeded")
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		_, _ = server.CallTool(ctx, "write_file", map[string]any{"text": strings.Repeat("x", 32<<20)})
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("a call with more data than the connection buffers did not end at its time limit")
	}
}
