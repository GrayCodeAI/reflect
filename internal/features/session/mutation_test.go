package session

import (
	"reflect"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestRemoveLastExchangesSkipsToolMessages(t *testing.T) {
	messages := []types.RelayMessage{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
		{Role: "tool_result", Content: "three"},
	}
	got, removed := RemoveLastExchanges(messages, 1)
	if removed != 1 || len(got) != 1 || got[0].Role != "system" {
		t.Fatalf("got messages=%#v removed=%d", got, removed)
	}
}

func TestRemoveLastExchangesDoesNotRemoveIncompletePair(t *testing.T) {
	messages := []types.RelayMessage{{Role: "system"}, {Role: "user", Content: "only user"}}
	got, removed := RemoveLastExchanges(messages, 1)
	if removed != 0 || len(got) != len(messages) {
		t.Fatalf("got messages=%#v removed=%d", got, removed)
	}
}

func TestRemoveLastExchangesRemovesTheWholeTurn(t *testing.T) {
	before := []types.RelayMessage{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}}
	for name, turn := range map[string][]types.RelayMessage{
		"with a tool call": {
			{Role: "user", Content: "three"},
			{Role: "assistant", ToolUse: []types.ToolCall{{ID: "a", Name: "Read"}}},
			{Role: "user", Content: "package main", ToolResults: []types.ToolResult{{ToolUseID: "a", Content: "package main"}}},
			{Role: "assistant", Content: "four"},
		},
		"without an answer": {{Role: "user", Content: "three"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, removed := RemoveLastExchanges(append(slices.Clone(before), turn...), 1)
			if removed != 1 || !reflect.DeepEqual(got, before) {
				t.Errorf("removed %d, left %+v, want %+v", removed, got, before)
			}
		})
	}
}
