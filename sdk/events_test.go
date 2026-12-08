package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/acp"
)

func TestValidateEventPage(t *testing.T) {
	tests := []struct {
		name string
		page EventPage
		ok   bool
	}{
		{"idle", EventPage{Next: 3}, true},
		{"next", EventPage{Events: []Event{{Seq: 4}, {Seq: 5}}, Next: 5}, true},
		{"duplicate cursor", EventPage{Events: []Event{{Seq: 3}}, Next: 3}, false},
		{"cursor skipped ahead", EventPage{Events: []Event{{Seq: 4}}, Next: 5}, false},
		{"empty backlog", EventPage{Next: 3, More: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateEventPage(tt.page, 3); (err == nil) != tt.ok {
				t.Fatalf("validateEventPage returned %v", err)
			}
		})
	}
}

func TestEventFollowersStopOnReleaseCloseAndCancel(t *testing.T) {
	ctx, dead := context.WithTimeout(t.Context(), 5*time.Second)
	defer dead()
	local, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	started := make(chan string, 3)
	go serveFollowPeer(peer, started)
	transport, err := acp.Connect(ctx, local, local)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, stop := context.WithCancel(ctx)
	c := &Client{Transport: transport, stop: stop, lifetime: lifetime}
	defer func() { _ = c.Close() }()
	type observed struct {
		events []uint64
		err    error
	}
	results := make(map[string]chan observed)
	cancels := make(map[string]context.CancelFunc)
	for _, id := range []string{"cancel", "release", "close"} {
		results[id] = make(chan observed, 1)
		followCtx, cancel := context.WithCancel(ctx)
		cancels[id] = cancel
		defer cancel()
		go func(id string, done chan<- observed) {
			var got observed
			for event, err := range c.FollowEvents(followCtx, id, 41, 2) {
				if err != nil {
					got.err = err
					break
				}
				got.events = append(got.events, event.Seq)
			}
			done <- got
		}(id, results[id])
	}
	for range 3 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("an event follower failed to reach its idle long poll")
		}
	}
	check := func(id string, wantErr error) {
		t.Helper()
		select {
		case got := <-results[id]:
			if len(got.events) != 1 || got.events[0] != 42 || !errors.Is(got.err, wantErr) {
				t.Fatalf("%s: %+v", id, got)
			}
		case <-ctx.Done():
			t.Fatalf("%s: did not stop", id)
		}
	}
	cancels["cancel"]()
	check("cancel", context.Canceled)
	if err := c.ReleaseSession(ctx, "release"); err != nil {
		t.Fatal(err)
	}
	check("release", nil)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	check("close", nil)
}

// Return an empty wakeup followed by an event, then leave the watch pending.
// A local follower must stop even while the peer still holds the last RPC.
func serveFollowPeer(conn net.Conn, started chan<- string) {
	scanner := bufio.NewScanner(conn)
	encoder := json.NewEncoder(conn)
	counts := make(map[string]int)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct {
				SessionID string `json:"sessionId"`
				After     uint64
			}
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			return
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]int{"protocolVersion": 1}
		case "session/close":
			result = map[string]string{"sessionId": request.Params.SessionID}
		case "session/watchEvents":
			id, after := request.Params.SessionID, request.Params.After
			counts[id]++
			switch counts[id] {
			case 1:
				result = EventPage{Next: after}
			case 2:
				result = EventPage{Events: []Event{{Seq: after + 1}}, Next: after + 1}
			default:
				started <- id
				continue
			}
		}
		if encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}) != nil {
			return
		}
	}
}
