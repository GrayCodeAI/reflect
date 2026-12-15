package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestSessionCheckpointPolicy_FailClosedBeforeToolDispatch(t *testing.T) {
	executed := false
	stub := &countingExecTool{ran: &executed}
	sess := NewSession("test", "test", "sys", tool.NewRegistry(stub))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	var flushes atomic.Int32
	var failFlush atomic.Bool
	wb := session.NewWriteBehind(session.WriteBehindOptions{
		MaxDelay: 50_000_000,
		Write: func(events []eventlog.WireEvent) error {
			flushes.Add(1)
			if failFlush.Load() {
				return errors.New("disk full")
			}
			return nil
		},
	})
	sess.Persistence().SetWriteBehind(wb)
	wb.Enqueue(eventlog.WireEvent{Type: eventlog.UserMessage})

	// Healthy flush persists pending batch before dispatching tool.
	ch := make(chan StreamEvent, 8)
	res := sess.Tools().ExecuteOne(context.Background(), types.ToolCall{ID: "c1", Name: "Read"}, nil, ch, 0, "test")
	if res.isErr || !executed || flushes.Load() == 0 {
		t.Fatalf("expected healthy checkpoint + tool execution, got isErr=%v executed=%v flushes=%d", res.isErr, executed, flushes.Load())
	}

	// Failing flush prevents tool dispatch fail-closed.
	executed = false
	failFlush.Store(true)
	wb.Enqueue(eventlog.WireEvent{Type: eventlog.ToolCall})
	res = sess.Tools().ExecuteOne(context.Background(), types.ToolCall{ID: "c2", Name: "Read"}, nil, ch, 0, "test")
	if executed || !res.isErr || !strings.Contains(res.output, "session checkpoint failed") {
		t.Fatalf("expected fail-closed checkpoint error before dispatch, got executed=%v isErr=%v out=%q", executed, res.isErr, res.output)
	}
}

type noopStreamClient struct{ called *atomic.Bool }

func (c *noopStreamClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	c.called.Store(true)
	return &types.RelayResponse{Content: "hi"}, nil
}

func (c *noopStreamClient) StreamChatContinue(context.Context, []types.RelayMessage, types.ChatOptions, types.ContinuationConfig) (*types.StreamResult, error) {
	c.called.Store(true)
	return &types.StreamResult{}, nil
}

func TestSpillPreviewHeadTail_IncludesExactNotice(t *testing.T) {
	got := spillPreviewHeadTail(strings.Repeat("H", 200)+strings.Repeat("M", 500)+strings.Repeat("T", 200), "/tmp/out.txt", 100, 100)
	if !strings.Contains(got, "Omitted 700 bytes.") || !strings.Contains(got, "/tmp/out.txt") {
		t.Fatalf("unexpected head-tail spill preview: %q", got)
	}
}

func TestSessionCheckpointPolicy_FailClosedBeforeLLMStream(t *testing.T) {
	var called atomic.Bool
	sess := NewSessionWithClient(&noopStreamClient{called: &called}, "test", "test", "sys", nil, false)
	sess.AddUser("hello")

	wb := session.NewWriteBehind(session.WriteBehindOptions{
		MaxDelay: 50_000_000,
		Write: func(events []eventlog.WireEvent) error {
			return errors.New("wal write error")
		},
	})
	sess.Persistence().SetWriteBehind(wb)
	wb.Enqueue(eventlog.WireEvent{Type: eventlog.UserMessage})

	evCh, err := sess.Stream(context.Background())
	if err != nil {
		t.Fatalf("Stream start error: %v", err)
	}
	var gotErr string
	for ev := range evCh {
		if ev.Type == "error" {
			gotErr = ev.Content
		}
	}
	if called.Load() {
		t.Fatal("LLM Stream was called despite failed checkpoint flush")
	}
	if !strings.Contains(gotErr, "session checkpoint failed") {
		t.Fatalf("expected checkpoint failure stream error, got %q", gotErr)
	}
}
