package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// streamableServer answers as the official SDK servers do. It wants both
// content types accepted, its session id sent back and the initialized
// notification before the first request, and it answers with an event stream.
type streamableServer struct {
	mu          sync.Mutex
	session     string
	initialized bool
	sessions    int
}

func (s *streamableServer) endSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session = ""
}

func (s *streamableServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if accept := r.Header.Get("Accept"); !strings.Contains(accept, "application/json") || !strings.Contains(accept, "text/event-stream") {
		http.Error(w, "Not Acceptable: Client must accept both application/json and text/event-stream", http.StatusNotAcceptable)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Method == "initialize" {
		s.sessions++
		s.session, s.initialized = fmt.Sprintf("session-%d", s.sessions), false
		w.Header().Set("Mcp-Session-Id", s.session)
	} else if sent := r.Header.Get("Mcp-Session-Id"); sent == "" {
		http.Error(w, "Bad Request: Mcp-Session-Id header is required", http.StatusBadRequest)
		return
	} else if sent != s.session {
		http.Error(w, "Session not found", http.StatusNotFound)
		return
	}
	var result string
	switch req.Method {
	case "initialize":
		result = `{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}`
	case "notifications/initialized":
		s.initialized = true
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		result = `{"tools":[{"name":"echo","inputSchema":{}}]}`
	case "tools/call":
		result = `{"content":[{"type":"text","text":"alive"}]}`
	}
	if req.Method != "initialize" && !s.initialized {
		http.Error(w, "Received request before initialization was complete", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	// Other messages may come first. A request of the server has its own ids.
	fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
	fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":\"ping\"}\n\n", req.ID)
	fmt.Fprintf(w, "event: message\ndata:{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", req.ID, result)
}

func TestStreamableHTTPServer(t *testing.T) {
	for name, connect := range map[string]func(context.Context, string, string, map[string]string) (*HTTPServer, error){
		"http": ConnectHTTP, "sse": ConnectSSE,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := &streamableServer{}
			srv := httptest.NewServer(fixture)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()

			client, err := connect(ctx, "fixture", srv.URL, nil)
			if err != nil {
				t.Fatalf("cannot connect: %v", err)
			}
			tools, err := client.ListTools(ctx)
			if err != nil || len(tools) != 1 {
				t.Fatalf("tools = %v, error = %v", tools, err)
			}
			if got, err := client.CallTool(ctx, "echo", nil); err != nil || got != "alive" {
				t.Fatalf("call = %q, error = %v", got, err)
			}
			// The server restarted, or ended a session that was idle for long.
			fixture.endSession()
			if got, err := client.CallTool(ctx, "echo", nil); err != nil || got != "alive" {
				t.Fatalf("call after the session ended = %q, error = %v", got, err)
			}
		})
	}
}
