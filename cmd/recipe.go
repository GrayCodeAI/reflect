package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"gopkg.in/yaml.v3"
)

// Recipe is the simplified, versioned recipe file (G39). Schema is frozen
// by docs/plans/top20-p2-extras.md: unknown fields are rejected, and the
// only model-related field is a model-name pass-through (Relay owns
// providers, catalogues, and protocols).
type Recipe struct {
	Version      int                             `yaml:"version"`
	Name         string                          `yaml:"name"`
	Instructions string                          `yaml:"instructions"`
	MCPServers   []reflectconfig.MCPServerConfig `yaml:"mcp_servers,omitempty"`
	Skills       []string                        `yaml:"skills,omitempty"`
	Params       *RecipeParams                   `yaml:"params,omitempty"`
}

// RecipeParams carries optional per-run limits/overrides.
type RecipeParams struct {
	Model        string  `yaml:"model,omitempty"`
	MaxTurns     int     `yaml:"max_turns,omitempty"`
	MaxBudgetUSD float64 `yaml:"max_budget_usd,omitempty"`
}

const (
	recipeSchemaVersion   = 1
	maxRecipeBytes        = 1 << 20
	maxRecipeInstructions = 64 << 10
	maxRecipeServers      = 32
	maxRecipeSkills       = 32
	maxRecipeTurns        = 1000
)

var recipeNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// LoadRecipe reads, strictly decodes, and validates a recipe file.
func LoadRecipe(path string) (*Recipe, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-supplied --recipe CLI path
	if err != nil {
		return nil, fmt.Errorf("recipe: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRecipeBytes+1))
	if err != nil {
		return nil, fmt.Errorf("recipe: read: %w", err)
	}
	if len(data) > maxRecipeBytes {
		return nil, fmt.Errorf("recipe: file exceeds %d bytes", maxRecipeBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var r Recipe
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("recipe: parse: %w", err)
	}
	// Reject trailing documents instead of silently ignoring them.
	var extra interface{}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("recipe: multiple YAML documents are not allowed")
		}
		return nil, fmt.Errorf("recipe: parse: %w", err)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// Validate enforces the minimal recipe schema.
func (r *Recipe) Validate() error {
	if r.Version != recipeSchemaVersion {
		return fmt.Errorf("recipe: version must be %d, got %d", recipeSchemaVersion, r.Version)
	}
	if !recipeNameRe.MatchString(r.Name) {
		return fmt.Errorf("recipe: name %q is invalid (letters, digits, '.', '_', '-', max 64 chars)", r.Name)
	}
	if strings.TrimSpace(r.Instructions) == "" {
		return fmt.Errorf("recipe: instructions are required")
	}
	if len(r.Instructions) > maxRecipeInstructions {
		return fmt.Errorf("recipe: instructions exceed %d bytes", maxRecipeInstructions)
	}
	if len(r.MCPServers) > maxRecipeServers {
		return fmt.Errorf("recipe: at most %d mcp_servers are allowed", maxRecipeServers)
	}
	seenServers := make(map[string]bool, len(r.MCPServers))
	for i := range r.MCPServers {
		srv := &r.MCPServers[i]
		if err := validateRecipeMCPServer(srv); err != nil {
			return err
		}
		if seenServers[srv.Name] {
			return fmt.Errorf("recipe: duplicate mcp_server name %q", srv.Name)
		}
		seenServers[srv.Name] = true
	}
	if len(r.Skills) > maxRecipeSkills {
		return fmt.Errorf("recipe: at most %d skills are allowed", maxRecipeSkills)
	}
	seenSkills := make(map[string]bool, len(r.Skills))
	for _, skill := range r.Skills {
		if skill == "" || skill != strings.TrimSpace(skill) || strings.ContainsAny(skill, `/\`) || strings.Contains(skill, "..") {
			return fmt.Errorf("recipe: invalid skill name %q (names only, no paths)", skill)
		}
		if seenSkills[skill] {
			return fmt.Errorf("recipe: duplicate skill %q", skill)
		}
		seenSkills[skill] = true
	}
	if r.Params != nil {
		if strings.ContainsAny(r.Params.Model, " \t\r\n") {
			return fmt.Errorf("recipe: params.model %q contains whitespace", r.Params.Model)
		}
		if r.Params.MaxTurns < 0 || r.Params.MaxTurns > maxRecipeTurns {
			return fmt.Errorf("recipe: params.max_turns must be between 0 and %d", maxRecipeTurns)
		}
		if r.Params.MaxBudgetUSD < 0 || math.IsNaN(r.Params.MaxBudgetUSD) || math.IsInf(r.Params.MaxBudgetUSD, 0) {
			return fmt.Errorf("recipe: params.max_budget_usd must be a finite non-negative number")
		}
	}
	return nil
}

func validateRecipeMCPServer(srv *reflectconfig.MCPServerConfig) error {
	if srv.Name == "" {
		return fmt.Errorf("recipe: mcp_server name is required")
	}
	switch strings.ToLower(strings.TrimSpace(srv.Type)) {
	case "", "stdio":
		if srv.Command == "" {
			return fmt.Errorf("recipe: mcp_server %q: command is required for stdio transport", srv.Name)
		}
		if srv.URL != "" {
			return fmt.Errorf("recipe: mcp_server %q: url is not allowed for stdio transport", srv.Name)
		}
	case "http", "sse", "websocket":
		if srv.Command != "" {
			return fmt.Errorf("recipe: mcp_server %q: command is not allowed for %s transport", srv.Name, srv.Type)
		}
		u, err := url.Parse(srv.URL)
		if err != nil || u.Host == "" {
			return fmt.Errorf("recipe: mcp_server %q: invalid url %q", srv.Name, srv.URL)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ws", "wss":
		default:
			return fmt.Errorf("recipe: mcp_server %q: unsupported url scheme %q", srv.Name, u.Scheme)
		}
	default:
		return fmt.Errorf("recipe: mcp_server %q: unsupported transport %q", srv.Name, srv.Type)
	}
	return nil
}

// validateExecRecipeCombo rejects flag combinations the recipe path cannot
// honour honestly (fan-out attempts reload settings from disk).
func validateExecRecipeCombo(recipePath string, fanout int) error {
	if recipePath != "" && fanout > 1 {
		return fmt.Errorf("--recipe is not supported with --fanout")
	}
	return nil
}

// recipePrompt composes instructions + rendered skills + the user prompt.
func recipePrompt(r *Recipe, prompt string, runner skillRunner) (string, error) {
	parts := []string{strings.TrimSpace(r.Instructions)}
	for _, skill := range r.Skills {
		rendered, err := runner.Run(skill)
		if err != nil {
			return "", fmt.Errorf("recipe skill %q: %w", skill, err)
		}
		parts = append(parts, rendered)
	}
	if p := strings.TrimSpace(prompt); p != "" {
		parts = append(parts, p)
	}
	return strings.Join(parts, "\n\n"), nil
}

// applyRecipeToSettings merges recipe MCP servers into settings (a recipe
// server replaces a same-named settings entry for this run) and applies
// the recipe budget only when no budget is already configured.
func applyRecipeToSettings(r *Recipe, settings *reflectconfig.Settings) {
	if r == nil || settings == nil {
		return
	}
	for _, srv := range r.MCPServers {
		replaced := false
		for i := range settings.MCPServers {
			if settings.MCPServers[i].Name == srv.Name {
				settings.MCPServers[i] = srv
				replaced = true
				break
			}
		}
		if !replaced {
			settings.MCPServers = append(settings.MCPServers, srv)
		}
	}
	if r.Params != nil && r.Params.MaxBudgetUSD > 0 && settings.MaxBudgetUSD == 0 {
		settings.MaxBudgetUSD = r.Params.MaxBudgetUSD
	}
}

// recipeModel returns the recipe model override, or "" when unset.
func recipeModel(r *Recipe) string {
	if r == nil || r.Params == nil {
		return ""
	}
	return strings.TrimSpace(r.Params.Model)
}

// recipeMaxTurns applies precedence: an explicit CLI --max-turns wins,
// otherwise the recipe limit applies.
func recipeMaxTurns(r *Recipe, cliMaxTurns int) int {
	if cliMaxTurns != 0 || r == nil || r.Params == nil {
		return cliMaxTurns
	}
	return r.Params.MaxTurns
}
