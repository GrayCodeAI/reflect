package commandmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestCommandModelProcess(t *testing.T) {
	mode := os.Getenv("REFLECT_TEST_MODEL_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "reply":
		var req request
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil || req.Version != 1 || req.Model != "fixture" || req.System != "profile prompt" || len(req.Messages) != 1 {
			t.Fatalf("unexpected model request: %+v, %v", req, err)
		}
		fmt.Print(`{"text":"looking","tool_calls":[{"id":"c1","name":"Read","arguments":{"path":"demo"}}]}`)
	case "malformed":
		fmt.Print(`{"tool_calls":[{"id":"c1","name":"Read"},{"id":"c1","name":"Read"}]}`)
	case "empty":
		fmt.Print("{}")
	case "fail":
		_, _ = fmt.Fprint(os.Stderr, "model failed")
		os.Exit(7)
	}
	os.Exit(0)
}

func TestCommandModelProtocol(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{Config: Config{Executable: binary, Args: []string{"-test.run=^TestCommandModelProcess$"}, Model: "fixture"}}
	if err := client.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t.Setenv("REFLECT_TEST_MODEL_HELPER", "reply")
	messages := []types.RelayMessage{{Role: "user", Content: "inspect demo"}}
	stream, err := client.StreamChatContinue(ctx, messages, types.ChatOptions{System: "profile prompt"}, types.ContinuationConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"content", "tool_call", "done"} {
		ev := <-stream.Events
		if ev.Type != kind {
			t.Fatalf("got %+v, want %s", ev, kind)
		}
		if kind == "tool_call" && (ev.ToolCall == nil || ev.ToolCall.Name != "Read" || ev.ToolCall.ID != "c1" || ev.ToolCall.Arguments["path"] != "demo") {
			t.Fatalf("bad tool call %+v", ev)
		}
	}
	for _, mode := range []string{"empty", "malformed", "fail"} {
		t.Setenv("REFLECT_TEST_MODEL_HELPER", mode)
		if _, err := client.Chat(ctx, nil, types.ChatOptions{}); err == nil {
			t.Fatalf("accepted %s response", mode)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := client.Chat(cancelled, nil, types.ChatOptions{}); err != context.Canceled {
		t.Fatalf("cancellation: %v", err)
	}
	if (Config{Executable: "./some-file", Model: "fixture"}).Validate() == nil {
		t.Fatal("accepted relative path")
	}
}
