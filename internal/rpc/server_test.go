package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// fakeChat returns canned responses so the RPC server can be exercised
// end-to-end without a provider.
type fakeChat struct{}

func (fakeChat) Chat(_ context.Context, _ []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	return &types.RelayResponse{Content: "hello from fake"}, nil
}

func (fakeChat) StreamChatContinue(_ context.Context, msgs []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent)
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestPingAndGetState(t *testing.T) {
	srv := New(func(string) (*engine.Session, error) {
		t.Fatal("factory must not be called for ping/get_state")
		return nil, nil
	})
	in := `{"id":"1","type":"ping"}` + "\n" + `{"id":"2","type":"get_state"}` + "\n"
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 responses, got %d: %q", len(lines), out.String())
	}
	var first struct {
		ID      json.RawMessage `json:"id"`
		Type    string          `json:"type"`
		Command string          `json:"command"`
		Success bool            `json:"success"`
		Data    map[string]any  `json:"data"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first.Command != "ping" || !first.Success || first.Data["pong"] != true {
		t.Fatalf("ping response = %+v", first)
	}
	var second struct {
		Command string         `json:"command"`
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if second.Command != "get_state" || !second.Success || second.Data["server"] != "reflect" {
		t.Fatalf("get_state response = %+v", second)
	}
}

func TestUnknownCommandAndParseError(t *testing.T) {
	srv := New(nil)
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader("not json\n{\"id\":\"9\",\"type\":\"bogus\"}\n"), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 responses, got %q", out.String())
	}
	var first struct {
		Command string `json:"command"`
		Success *bool  `json:"success"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first.Command != "parse" || first.Success == nil || *first.Success || first.Error == nil {
		t.Fatalf("parse error response = %s", lines[0])
	}
	var second struct {
		Command string `json:"command"`
		Success *bool  `json:"success"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if second.Command != "bogus" || second.Success == nil || *second.Success {
		t.Fatalf("unknown command response = %s", lines[1])
	}
}

func TestPromptRunsSessionAndStreams(t *testing.T) {
	called := make(chan string, 1)
	srv := New(func(cwd string) (*engine.Session, error) {
		called <- cwd
		reg := tool.NewRegistry()
		return engine.NewSessionWithClient(fakeChat{}, "fake", "fake-model", "sys", reg, false), nil
	})
	done := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		_ = srv.Serve(context.Background(), strings.NewReader(`{"id":"1","type":"prompt","message":"hi","cwd":"/tmp/proj"}`+"\n"), &out)
		done <- nil
		_ = out
	}()
	select {
	case cwd := <-called:
		if cwd != "/tmp/proj" {
			t.Fatalf("factory cwd = %q", cwd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("factory never called")
	}
	// Drain until settled by feeding EOF is handled inside Serve; the
	// goroutine above already returned on input exhaustion.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after EOF")
	}
}

func TestServeEmptyInput(t *testing.T) {
	srv := New(nil)
	if err := srv.Serve(context.Background(), strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
}
