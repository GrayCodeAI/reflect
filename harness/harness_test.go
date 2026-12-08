package harness_test

import (
	"context"
	"testing"

	"github.com/GrayCodeAI/reflect/harness"
)

// Implement each native contract using only the public package.
type model struct{}

func (model) Chat(context.Context, []harness.Message, harness.ChatOptions) (*harness.Response, error) {
	return &harness.Response{Content: "local reply"}, nil
}

func (model) StreamChatContinue(context.Context, []harness.Message, harness.ChatOptions, harness.ContinuationConfig) (*harness.StreamResult, error) {
	events := make(chan harness.ModelEvent, 2)
	events <- harness.ModelEvent{Type: "content", Content: "local reply"}
	events <- harness.ModelEvent{Type: "done", StopReason: "end_turn"}
	close(events)
	return &harness.StreamResult{Events: events}, nil
}

type journal struct {
	onEvent harness.JournalListener
}

func (j journal) Restore(wire []harness.WireEvent) (*harness.Journal, error) {
	return harness.RestoreJournal(wire, j.onEvent)
}

func (journal) Export(log *harness.Journal) ([]harness.WireEvent, error) {
	return harness.ExportJournal(log)
}

func TestPublicNativeServices(t *testing.T) {
	observed := 0
	j := journal{onEvent: func(harness.JournalEvent) { observed++ }}
	plugins := []harness.Plugin{
		{Name: "model.local", Model: func(harness.ModelBinding) harness.ModelBinding {
			return harness.ModelBinding{Provider: "local", Model: "example", Client: model{}}
		}},
		{Name: "journal.audit", Journal: j},
		{Name: "loop.health", Loop: func(_ context.Context, _ *harness.Session, out chan<- harness.StreamEvent) {
			out <- harness.StreamEvent{Type: "done"}
		}},
		{Name: "prompt.project", Prompt: func(ctx context.Context, input harness.PromptContext) (string, error) {
			return "Review " + input.Workspace, ctx.Err()
		}},
	}
	for _, plugin := range plugins {
		if _, err := plugin.Provider(); err != nil {
			t.Fatal(err)
		}
	}
	log, err := j.Restore(nil)
	if err != nil {
		t.Fatal(err)
	}
	log.AppendTurnStart(1)
	wire, err := j.Export(log)
	if err != nil || observed != 1 || len(wire) != 1 {
		t.Fatalf("observed=%d wire=%v err=%v", observed, wire, err)
	}
	restored, err := j.Restore(wire)
	if err != nil || restored.Len() != 1 {
		t.Fatalf("journal replay failed: %v", err)
	}
}
