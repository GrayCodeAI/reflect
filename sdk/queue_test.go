package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/acp"
)

func TestWithdrawQueuedTurnWhileFirstIsRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	clientEnd, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	firstStarted := make(chan struct{})
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- serveQueuePeer(peer, firstStarted)
	}()
	conn, err := acp.Connect(ctx, clientEnd, clientEnd)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, stop := context.WithCancel(ctx)
	c := &Client{Transport: conn, queues: make(map[string]*sessionQueue), maxQueued: 1, lifetime: lifetime, stop: stop}
	defer func() { _ = c.Close() }()
	enqueue := func(prompt string) *Turn {
		t.Helper()
		turn, err := c.Enqueue(ctx, "session", prompt)
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	first := enqueue("first")
	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second := enqueue("second")
	if _, err := c.Enqueue(ctx, "session", "excess"); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full queue: %v", err)
	}
	second.Cancel()
	if _, err := second.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued cancellation while first is active: %v", err)
	}
	third := enqueue("third")
	if err := c.ReleaseSession(ctx, "session"); err == nil {
		t.Fatal("released with queued work")
	}
	first.Cancel()
	if _, err := first.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("active cancellation: %v", err)
	}
	result, err := third.Wait(ctx)
	if err != nil || result.StopReason != "end_turn" {
		t.Fatalf("following prompt: %+v %v", result, err)
	}
	if err := c.ReleaseSession(ctx, "session"); err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func serveQueuePeer(peer net.Conn, started chan<- struct{}) error {
	// Read whole newline-delimited frames like the real ACP server. A bare
	// json.Decoder can stop before the newline, leaving the client's write
	// pending; cancelling the turn then interrupts it mid-frame and closes the client.
	reader, encoder := bufio.NewReader(peer), json.NewEncoder(peer)
	var promptID json.RawMessage
	for _, method := range []string{"initialize", "session/prompt", "session/cancel", "session/prompt", "session/close"} {
		var req struct {
			Method string
			ID     json.RawMessage
			Params struct{ Prompt []ContentBlock }
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		if err := json.Unmarshal(line, &req); err != nil {
			return err
		}
		if method != req.Method {
			return fmt.Errorf("expected %q, got %q", method, req.Method)
		}
		result := map[string]any{}
		switch method {
		case "initialize":
			result["protocolVersion"] = 1
		case "session/prompt":
			if promptID == nil {
				if len(req.Params.Prompt) != 1 || req.Params.Prompt[0].Text != "first" {
					return fmt.Errorf("unexpected first prompt %v", req.Params.Prompt)
				}
				promptID = req.ID
				close(started)
				continue
			}
			if len(req.Params.Prompt) != 1 || req.Params.Prompt[0].Text != "third" {
				return fmt.Errorf("unexpected subsequent prompt %v", req.Params.Prompt)
			}
			result["stopReason"] = "end_turn"
		case "session/cancel":
			req.ID = promptID
			result["stopReason"] = "cancelled"
		}
		if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			return err
		}
	}
	return nil
}
