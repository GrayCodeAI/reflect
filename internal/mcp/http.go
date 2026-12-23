package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxMCPResponseSize = 8 << 20
	maxMCPErrorBody    = 64 << 10
	sessionHeader      = "Mcp-Session-Id"
)

// HTTPServer represents an MCP server connected via HTTP or SSE transport.
type HTTPServer struct {
	Name    string
	URL     string
	Headers map[string]string
	Type    string // "http" or "sse"
	client  *http.Client
	mu      sync.Mutex
	nextID  int
	session string // id the server gave out in reply to initialize, if any
}

// ConnectHTTP connects to an MCP server via HTTP streamable transport.
func ConnectHTTP(ctx context.Context, name, url string, headers map[string]string) (*HTTPServer, error) {
	s := &HTTPServer{
		Name:    name,
		URL:     url,
		Headers: headers,
		Type:    "http",
		client:  &http.Client{Timeout: 60 * time.Second},
	}
	if err := s.initialize(ctx); err != nil {
		return nil, fmt.Errorf("mcp http init: %w", err)
	}
	return s, nil
}

// ConnectSSE connects to an MCP server via Server-Sent Events transport.
func ConnectSSE(ctx context.Context, name, url string, headers map[string]string) (*HTTPServer, error) {
	s := &HTTPServer{
		Name:    name,
		URL:     url,
		Headers: headers,
		Type:    "sse",
		client:  &http.Client{Timeout: 120 * time.Second},
	}
	if err := s.initialize(ctx); err != nil {
		return nil, fmt.Errorf("mcp sse init: %w", err)
	}
	return s, nil
}

// errSessionEnded: the server no longer knows our session. It did not run the
// request.
var errSessionEnded = errors.New("mcp session ended")

// initialize opens a session. Servers that keep one refuse other requests until
// they have seen the initialized notification.
func (s *HTTPServer) initialize(ctx context.Context) error {
	_, err := s.roundTrip(ctx, "initialize", map[string]interface{}{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "reflect", "version": "1.0.0"},
	})
	if err != nil {
		return err
	}
	if resp, err := s.post(ctx, jsonrpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"}); err == nil {
		_ = resp.Body.Close()
	}
	return nil
}

// Call sends a JSON-RPC request and returns the result.
func (s *HTTPServer) Call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	result, err := s.roundTrip(ctx, method, params)
	if errors.Is(err, errSessionEnded) {
		if err := s.initialize(ctx); err != nil {
			return nil, err
		}
		return s.roundTrip(ctx, method, params)
	}
	return result, err
}

// post sends one JSON-RPC message. The caller closes the response body.
func (s *HTTPServer) post(ctx context.Context, msg jsonrpcRequest) (*http.Response, error) {
	body, _ := json.Marshal(msg)
	httpReq, err := http.NewRequestWithContext(ctx, "POST", s.URL, bytes.NewReader(body))
	if err != nil {
		return nil, withoutURL(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	s.mu.Lock()
	session := s.session
	s.mu.Unlock()
	if msg.Method == "initialize" {
		session = "" // asks for a new one
	}
	if session != "" {
		httpReq.Header.Set(sessionHeader, session)
	}
	for k, v := range s.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := s.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("mcp %s request: %w", s.Type, withoutURL(err))
	}
	if resp.StatusCode == http.StatusNotFound && session != "" {
		_ = resp.Body.Close()
		return nil, errSessionEnded
	}
	return resp, nil
}

// withoutURL drops the URL that net/http and net/url put into their errors. The
// URL of a server may carry a key, and errors reach logs and the model.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func (s *HTTPServer) roundTrip(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.mu.Unlock()

	resp, err := s.post(ctx, jsonrpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxMCPErrorBody))
		return nil, fmt.Errorf("mcp %s: HTTP %d: %s", s.Type, resp.StatusCode, string(data))
	}
	if method == "initialize" {
		s.mu.Lock()
		s.session = resp.Header.Get(sessionHeader)
		s.mu.Unlock()
	}

	// The server chooses between an event stream and plain JSON.
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return s.parseSSEResponse(resp.Body, id)
	}

	// HTTP: parse JSON-RPC response directly with an explicit memory bound.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("mcp %s read response: %w", s.Type, err)
	}
	if len(data) > maxMCPResponseSize {
		return nil, fmt.Errorf("mcp %s response exceeds %d byte limit", s.Type, maxMCPResponseSize)
	}
	var rpcResp jsonrpcResponse
	if err := json.Unmarshal(data, &rpcResp); err != nil {
		return nil, fmt.Errorf("mcp %s decode: %w", s.Type, err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp %s error %d: %s", s.Type, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func (s *HTTPServer) parseSSEResponse(body io.Reader, id int) (json.RawMessage, error) {
	limited := &io.LimitedReader{R: body, N: maxMCPResponseSize + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64<<10), maxMCPResponseSize)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var rpcResp jsonrpcResponse
		if err := json.Unmarshal([]byte(data), &rpcResp); err != nil {
			continue
		}
		// A message with a method is a request of the server, with its own ids.
		if rpcResp.ID == id && rpcResp.Method == "" {
			if rpcResp.Error != nil {
				return nil, fmt.Errorf("mcp sse error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
			}
			return rpcResp.Result, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("mcp sse scan response: %w", err)
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("mcp sse response exceeds %d byte limit", maxMCPResponseSize)
	}
	return nil, fmt.Errorf("mcp sse: no response for request %d", id)
}

// ListTools returns tools from the HTTP/SSE MCP server.
func (s *HTTPServer) ListTools(ctx context.Context) ([]Tool, error) {
	result, err := s.Call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return resp.Tools, nil
}

// CallTool invokes a tool on the HTTP/SSE MCP server.
func (s *HTTPServer) CallTool(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	result, err := s.Call(ctx, "tools/call", map[string]interface{}{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}
	// Reuse the shared reflect so the HTTP/SSE transport honors the spec's
	// isError flag identically to the stdio transport: a remote tool failure
	// must surface as a Go error, not a successful result.
	return parseToolCallResult(result)
}

// Close is a no-op for HTTP/SSE servers (no persistent connection).
func (s *HTTPServer) Close() error { return nil }
