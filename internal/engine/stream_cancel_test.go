package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// unfinishedClient never finishes an answer. It either does not get past opening
// the stream or stops after half a sentence.
type unfinishedClient struct{ open bool }

func (unfinishedClient) ManagesResilience() bool { return true }

func (unfinishedClient) Chat(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c unfinishedClient) StreamChatContinue(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	if !c.open {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ch := make(chan types.RelayStreamEvent, 1)
	ch <- types.RelayStreamEvent{Type: "content", Content: "The bug is in"}
	return &types.StreamResult{Events: ch}, nil
}

// Hosts take a stream that closes without a last event for a finished task.
func TestStreamReportsCancellationInsideAModelCall(t *testing.T) {
	for name, open := range map[string]bool{"opening the stream": false, "reading the answer": true} {
		t.Run(name, func(t *testing.T) {
			for range 20 { // the last event used to be dropped at random
				s := NewSessionWithClient(unfinishedClient{open: open}, "test", "test-model", "", nil, false)
				s.evalStateDir = t.TempDir()
				s.AddUser("find the bug")
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				ch, err := s.Stream(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var last StreamEvent
				for ev := range ch {
					if ev.Type == "done" || ev.Type == "error" {
						last = ev
					}
				}
				cancel()
				if last.Type != "done" || last.StopReason != StopTimeout {
					t.Fatalf("last event = %+v, want done with %q", last, StopTimeout)
				}
			}
		})
	}
}

func TestStoppedSubAgentIsNotCompleted(t *testing.T) {
	s := NewSessionWithClient(unfinishedClient{open: true}, "test", "test-model", "", tool.NewRegistry(), false)
	s.evalStateDir = t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	res, err := s.spawnSubAgentRequest(ctx, agentcontracts.SpawnRequest{Prompt: "find the bug"}, 0)
	if !errors.Is(err, context.DeadlineExceeded) || res.Status != agentcontracts.StatusFailed {
		t.Fatalf("a sub-agent that ran out of time is %q (error %v)", res.Status, err)
	}
	if res.Output == "" {
		t.Error("its partial answer is lost")
	}
}
