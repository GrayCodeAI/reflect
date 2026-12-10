package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/plugin"
)

func TestSkillTool_PolicyAndRendering(t *testing.T) {
	// Default-on curator recording must not touch real state in tests.
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	runtime := plugin.NewRuntimeSkillProvider("test-policy")
	runtime.AddSkill(plugin.SkillEntry{
		Name:         "allowed-skill",
		Description:  "Skill available to model",
		Content:      "Follow these steps...",
		ResourceBase: "/path/to/resources",
		Invocation:   plugin.NewInvocationPolicy(true, true),
	})
	runtime.AddSkill(plugin.SkillEntry{
		Name:        "human-only-skill",
		Description: "Skill for user only",
		Content:     "Secret manual instructions...",
		Invocation:  plugin.NewInvocationPolicy(false, true),
	})

	disposer := plugin.DefaultRegistry.Register(runtime)
	defer disposer()

	ctx := context.Background()
	skillTool := SkillTool{}

	// 1. List skills should only include model-invocable skill
	listOut, err := skillTool.Execute(ctx, nil)
	if err != nil {
		t.Fatalf("list skills failed: %v", err)
	}
	if !strings.Contains(listOut, "allowed-skill") {
		t.Fatalf("list output %q should contain allowed-skill", listOut)
	}
	if strings.Contains(listOut, "human-only-skill") {
		t.Fatalf("list output %q should NOT contain human-only-skill", listOut)
	}

	// 2. Fetch allowed-skill should return canonical rendering
	inputAllowed, _ := json.Marshal(map[string]string{"skill": "allowed-skill"})
	renderOut, err := skillTool.Execute(ctx, inputAllowed)
	if err != nil {
		t.Fatalf("execute allowed-skill failed: %v", err)
	}
	if !strings.Contains(renderOut, "# Skill: allowed-skill") {
		t.Fatalf("render output missing header: %s", renderOut)
	}
	if !strings.Contains(renderOut, "Provider: test-policy") {
		t.Fatalf("render output missing provider: %s", renderOut)
	}
	if !strings.Contains(renderOut, "Resource Base: /path/to/resources") {
		t.Fatalf("render output missing resource base: %s", renderOut)
	}
	if !strings.Contains(renderOut, "Follow these steps...") {
		t.Fatalf("render output missing content: %s", renderOut)
	}

	// 3. Fetch human-only skill should return distinct policy restricted error
	inputRestricted, _ := json.Marshal(map[string]string{"skill": "human-only-skill"})
	_, err = skillTool.Execute(ctx, inputRestricted)
	if err == nil {
		t.Fatal("expected error requesting human-only skill, got nil")
	}
	if !strings.Contains(err.Error(), "policy restricted") {
		t.Fatalf("error %q should mention 'policy restricted'", err.Error())
	}
}

// TestSkillTool_LoadsRefOnDemand covers L2 progressive disclosure:
// a references/ file loads by name, traversal is confined, and a
// missing ref lists what is available.
func TestSkillTool_LoadsRefOnDemand(t *testing.T) {
	base := t.TempDir()
	refDir := filepath.Join(base, "references")
	if err := os.MkdirAll(refDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refDir, "checklist.md"), []byte("L2 checklist body"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := plugin.NewRuntimeSkillProvider("test-ref")
	runtime.AddSkill(plugin.SkillEntry{
		Name:         "ref-skill",
		Description:  "Skill with references",
		Content:      "L1 body @ref(checklist.md)",
		ResourceBase: base,
		Invocation:   plugin.NewInvocationPolicy(true, true),
	})
	disposer := plugin.DefaultRegistry.Register(runtime)
	defer disposer()

	ctx := context.Background()
	skillTool := SkillTool{}
	out, err := skillTool.Execute(ctx, json.RawMessage(`{"skill":"ref-skill","ref":"checklist.md"}`))
	if err != nil {
		t.Fatalf("load ref: %v", err)
	}
	if !strings.Contains(out, "L2 checklist body") || !strings.Contains(out, "reference: checklist.md") {
		t.Fatalf("ref output = %q", out)
	}
	// L1 body must not be returned when a ref is requested.
	if strings.Contains(out, "L1 body") {
		t.Fatalf("ref output leaked L1 body: %q", out)
	}

	if _, err := skillTool.Execute(ctx, json.RawMessage(`{"skill":"ref-skill","ref":"missing.md"}`)); err == nil ||
		!strings.Contains(err.Error(), "checklist.md") {
		t.Fatalf("missing ref err = %v, want available list", err)
	}
	// Traversal-style refs are confined to the base filename.
	out, err = skillTool.Execute(ctx, json.RawMessage(`{"skill":"ref-skill","ref":"../../checklist.md"}`))
	if err != nil {
		t.Fatalf("confined ref load: %v", err)
	}
	if !strings.Contains(out, "L2 checklist body") {
		t.Fatalf("confined ref output = %q", out)
	}
}
