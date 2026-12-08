package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestNestedPersonaKeepsImmediateParentCapabilitiesAndDepth(t *testing.T) {
	registry := tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{})
	registry.SetModelVisibility([]string{"Write"})
	parent := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "parent", registry, false)
	parent.SetChildPersonaResolver(func(context.Context, string) (ChildPersona, error) {
		return ChildPersona{Allow: []string{"Read"}, ReadOnly: true}, nil
	})
	req := agentcontracts.SpawnRequest{Prompt: "nested", SubagentType: "general"}
	driver := HarnessPlugin{Name: "test.recursive", Loop: func(ctx context.Context, s *Session, out chan<- StreamEvent) {
		childReg := s.Tools().Registry()
		if _, ok := childReg.Get("Write"); ok || !s.Tools().ReadOnlyBash() || childReg.IsModelVisible("Read") {
			out <- StreamEvent{Type: "error", Content: "nested session widened its registry, model surface, or shell mode"}
			return
		}
		nestedReq := req
		nestedReq.Persona = ""
		nested, err := s.SpawnController().Spawn(ctx, nestedReq)
		switch s.agentDepth {
		case 1:
			if err != nil {
				out <- StreamEvent{Type: "error", Content: err.Error()}
				return
			}
			out <- StreamEvent{Type: "content", Content: nested.Output}
		case 2:
			if err == nil || !strings.Contains(err.Error(), "max agent depth") {
				out <- StreamEvent{Type: "error", Content: fmt.Sprintf("unexpected depth check: %v", err)}
				return
			}
			out <- StreamEvent{Type: "content", Content: "nested-ok"}
		}
	}}
	plan := resolveEnginePlan(t, []HarnessPlugin{driver}, profile.Binding{ID: "loop", Plugin: driver.Name})
	if err := ApplyHarnessPlan(parent, plan, driver); err != nil {
		t.Fatal(err)
	}
	req.Persona = "reader"
	res, err := parent.SpawnController().Spawn(t.Context(), req)
	if err != nil || res.Output != "nested-ok" {
		t.Fatalf("spawn: %+v %v", res, err)
	}
	if _, ok := registry.Get("Write"); !ok || registry.IsModelVisible("Read") || parent.Tools().ReadOnlyBash() {
		t.Fatal("child mutated parent registry or shell mode")
	}
}

func TestChildCannotEnableAgentLoopUnderChatOnlyParent(t *testing.T) {
	parent := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "parent", tool.NewRegistry(tool.FileWriteTool{}), false)
	plan := resolveEnginePlan(t, nil, profile.Binding{ID: "loop", Plugin: "loop.chat"})
	if err := ApplyHarnessPlan(parent, plan); err != nil {
		t.Fatal(err)
	}
	agentLoop, err := ChildExecutionProvider("loop", "loop.agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	parent.SetChildPersonaResolver(func(context.Context, string) (ChildPersona, error) {
		return ChildPersona{Loop: &agentLoop}, nil
	})
	_, err = parent.SpawnController().Spawn(t.Context(), agentcontracts.SpawnRequest{Prompt: "task", Persona: "agent"})
	if err == nil || !strings.Contains(err.Error(), "chat-only") {
		t.Fatalf("expected parent chat-only restriction, got %v", err)
	}
}
