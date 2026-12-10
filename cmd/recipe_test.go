package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

func writeRecipe(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recipe.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const validRecipeYAML = `version: 1
name: my-recipe
instructions: |
  Do the thing carefully.
mcp_servers:
  - name: fs
    command: npx
    args: ["-y", "server-filesystem", "."]
  - name: remote
    type: http
    url: https://example.invalid/mcp
skills: [code-review]
params:
  model: some-model-id
  max_turns: 20
  max_budget_usd: 1.50
`

func TestLoadRecipeValid(t *testing.T) {
	r, err := LoadRecipe(writeRecipe(t, validRecipeYAML))
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "my-recipe" || !strings.Contains(r.Instructions, "Do the thing") {
		t.Errorf("unexpected recipe: %+v", r)
	}
	if len(r.MCPServers) != 2 || len(r.Skills) != 1 {
		t.Errorf("servers/skills = %d/%d", len(r.MCPServers), len(r.Skills))
	}
	if r.Params == nil || r.Params.Model != "some-model-id" || r.Params.MaxTurns != 20 || r.Params.MaxBudgetUSD != 1.5 {
		t.Errorf("params = %+v", r.Params)
	}
}

func TestLoadRecipeRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"unknown field":    "version: 1\nname: x\ninstructions: hi\nbogus_field: 1\n",
		"wrong version":    "version: 2\nname: x\ninstructions: hi\n",
		"missing version":  "name: x\ninstructions: hi\n",
		"missing name":     "version: 1\ninstructions: hi\n",
		"bad name":         "version: 1\nname: 'has spaces'\ninstructions: hi\n",
		"missing instr":    "version: 1\nname: x\n",
		"blank instr":      "version: 1\nname: x\ninstructions: '   '\n",
		"stdio no command": "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - name: s\n",
		"stdio with url":   "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - name: s\n    command: c\n    url: https://example.invalid\n",
		"http no url":      "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - name: s\n    type: http\n",
		"http bad url":     "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - name: s\n    type: http\n    url: '::bad'\n",
		"bad transport":    "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - name: s\n    type: carrier-pigeon\n    command: c\n",
		"dup server":       "version: 1\nname: x\ninstructions: hi\nmcp_servers:\n  - {name: s, command: c}\n  - {name: s, command: d}\n",
		"skill path":       "version: 1\nname: x\ninstructions: hi\nskills: ['../evil']\n",
		"dup skill":        "version: 1\nname: x\ninstructions: hi\nskills: [a, a]\n",
		"negative turns":   "version: 1\nname: x\ninstructions: hi\nparams: {max_turns: -1}\n",
		"negative budget":  "version: 1\nname: x\ninstructions: hi\nparams: {max_budget_usd: -2}\n",
		"nan budget":       "version: 1\nname: x\ninstructions: hi\nparams: {max_budget_usd: .nan}\n",
		"model with space": "version: 1\nname: x\ninstructions: hi\nparams: {model: 'a b'}\n",
		"second document":  "version: 1\nname: x\ninstructions: hi\n---\nversion: 1\nname: y\ninstructions: hi\n",
		"provider field":   "version: 1\nname: x\ninstructions: hi\nparams: {provider: anthropic}\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadRecipe(writeRecipe(t, content)); err == nil {
				t.Errorf("recipe must be rejected (%s):\n%s", name, content)
			}
		})
	}
}

type fakeSkillRunner map[string]string

func (f fakeSkillRunner) Run(name string) (string, error) {
	if s, ok := f[name]; ok {
		return s, nil
	}
	return "", fmt.Errorf("skill %q not found", name)
}

func TestRecipePromptCompositionAndSkillError(t *testing.T) {
	r := &Recipe{Version: 1, Name: "x", Instructions: "Be careful.", Skills: []string{"review"}}
	got, err := recipePrompt(r, "fix it", fakeSkillRunner{"review": "[Skill: review]\n\nCheck carefully."})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Be careful.", "[Skill: review]", "fix it"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if !strings.HasPrefix(got, "Be careful.") || !strings.HasSuffix(got, "fix it") {
		t.Errorf("unexpected order:\n%s", got)
	}
	if _, err := recipePrompt(r, "x", fakeSkillRunner{}); err == nil {
		t.Error("missing skill must error")
	}
}

func TestApplyRecipeToSettings(t *testing.T) {
	settings := reflectconfig.Settings{
		MaxBudgetUSD: 0,
		MCPServers:   []reflectconfig.MCPServerConfig{{Name: "fs", Command: "old"}},
	}
	r := &Recipe{
		Version: 1, Name: "x", Instructions: "hi",
		MCPServers: []reflectconfig.MCPServerConfig{
			{Name: "fs", Command: "new"},
			{Name: "extra", Command: "c"},
		},
		Params: &RecipeParams{MaxBudgetUSD: 2.5},
	}
	applyRecipeToSettings(r, &settings)
	if len(settings.MCPServers) != 2 || settings.MCPServers[0].Command != "new" || settings.MCPServers[1].Name != "extra" {
		t.Errorf("merged servers = %+v", settings.MCPServers)
	}
	if settings.MaxBudgetUSD != 2.5 {
		t.Errorf("budget = %v, want recipe budget applied when unset", settings.MaxBudgetUSD)
	}
	// Existing configured budget wins over the recipe.
	settings.MaxBudgetUSD = 9
	applyRecipeToSettings(r, &settings)
	if settings.MaxBudgetUSD != 9 {
		t.Errorf("budget = %v, want configured budget preserved", settings.MaxBudgetUSD)
	}
}

func TestRecipeParamsPrecedenceHelpers(t *testing.T) {
	r := &Recipe{Version: 1, Name: "x", Instructions: "hi", Params: &RecipeParams{Model: "m1", MaxTurns: 7}}
	if got := recipeMaxTurns(r, 0); got != 7 {
		t.Errorf("recipe turns = %d, want 7", got)
	}
	if got := recipeMaxTurns(r, 3); got != 3 {
		t.Errorf("CLI turns must win, got %d", got)
	}
	if got := recipeMaxTurns(nil, 3); got != 3 {
		t.Errorf("nil recipe must pass through, got %d", got)
	}
	if got := recipeModel(r); got != "m1" {
		t.Errorf("recipe model = %q", got)
	}
	if err := validateExecRecipeCombo("r.yaml", 3); err == nil {
		t.Error("recipe + fanout must be rejected")
	}
	if err := validateExecRecipeCombo("", 3); err != nil {
		t.Errorf("no recipe + fanout must be allowed: %v", err)
	}
}
