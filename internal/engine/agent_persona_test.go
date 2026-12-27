package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// Sub-agents used to change files without knowing the rules of the project.
func TestSubAgentsKnowTheProjectInstructions(t *testing.T) {
	const rule = "Never edit generated files."
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(rule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		req   agentcontracts.SpawnRequest
		fixed string
		want  int
	}{
		"general":                       {req: agentcontracts.SpawnRequest{SubagentType: "general"}, want: 1},
		"plan":                          {req: agentcontracts.SpawnRequest{SubagentType: "plan"}, want: 1},
		"explore":                       {req: agentcontracts.SpawnRequest{SubagentType: "explore"}},
		"persona":                       {req: agentcontracts.SpawnRequest{SubagentType: "general", Persona: "writer"}, want: 1},
		"the user's own prompt":         {req: agentcontracts.SpawnRequest{SubagentType: "general"}, fixed: "Be brief."},
		"persona with the user's":       {req: agentcontracts.SpawnRequest{SubagentType: "general", Persona: "writer"}, fixed: "Be brief."},
		"persona under one with a rule": {req: agentcontracts.SpawnRequest{SubagentType: "general", Persona: "writer"}, fixed: "## Project guidelines (" + filepath.Join(dir, "AGENTS.md") + ")\n\n" + rule, want: 1},
	} {
		var prompt string
		driver := HarnessPlugin{Name: "test.prompt", Loop: func(_ context.Context, s *Session, out chan<- StreamEvent) {
			prompt = s.Persistence().System()
			out <- StreamEvent{Type: "content", Content: "done"}
		}}
		parent := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "parent", tool.NewRegistry(tool.FileReadTool{}), false)
		parent.SetWorkingDir(dir)
		parent.SetChildPersonaResolver(func(context.Context, string) (ChildPersona, error) {
			return ChildPersona{Prompt: "You write."}, nil
		})
		if tc.fixed != "" {
			parent.SetFixedSystemPrompt(tc.fixed)
		}
		if err := ApplyHarnessPlan(parent, resolveEnginePlan(t, []HarnessPlugin{driver}, profile.Binding{ID: "loop", Plugin: driver.Name}), driver); err != nil {
			t.Fatal(err)
		}
		tc.req.Prompt = "task"
		if _, err := parent.SpawnController().Spawn(t.Context(), tc.req); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := strings.Count(prompt, rule); got != tc.want {
			t.Errorf("%s: the sub-agent has the instructions %d times, want %d", name, got, tc.want)
		}
	}
}
