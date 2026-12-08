package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// Freeze the names before registration. The host owns the approval policy for
// all implementations in a custom bundle, including every alias.
type externalNativeTool struct {
	tool.Tool
	name    string
	aliases []string
}

type schemaNativeTool struct {
	*externalNativeTool
	tool.SchemaProvider
}

func (t *externalNativeTool) Name() string      { return t.name }
func (t *externalNativeTool) Aliases() []string { return slices.Clone(t.aliases) }
func (*externalNativeTool) Untrusted() bool     { return true }

func replacementTools(ctx context.Context, p profile.Plan, workspace string) ([]tool.Tool, error) {
	name := p.Choice("tools")
	if name == "tools.empty" {
		return nil, nil
	}
	if name == "tools.ssh" {
		selected, err := selectedSSHWorkspace(ctx)
		if err != nil {
			return nil, err
		}
		return filterAvailableTools(selected, toolsFlagSet, parseToolListFromCLI(toolsFlag), parseToolListFromCLI(disallowedToolsFlag))
	}
	catalog := nativeRegistry.Load()
	if catalog == nil || catalog.definitions[name].Tools == nil {
		return nil, fmt.Errorf("tools provider %q unavailable", name)
	}
	dir, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	provided, err := catalog.definitions[name].Tools(ctx, engine.ToolsContext{Workspace: dir})
	if err != nil {
		return nil, fmt.Errorf("mount %s: %w", name, err)
	}
	names := map[string]bool{"default": true}
	for _, builtin := range nativeToolPlugins() {
		reserveToolNames(names, builtin.tool)
	}
	result := make([]tool.Tool, 0, len(provided))
	for i, candidate := range provided {
		if candidate == nil || (reflect.ValueOf(candidate).Kind() == reflect.Pointer && reflect.ValueOf(candidate).IsNil()) {
			return nil, fmt.Errorf("%s: tool %d is nil", name, i)
		}
		wire := toolWireNames(candidate)
		for _, n := range wire {
			key := strings.ToLower(n)
			if !plugin.ValidToolName(n) || names[key] || safety.ReservedToolName(n) || tool.IsReadOnly(n) {
				return nil, fmt.Errorf("%s: invalid, reserved, or duplicate tool name %q", name, n)
			}
			names[key] = true
		}
		wrapped := &externalNativeTool{Tool: candidate, name: wire[0], aliases: slices.Clone(wire[1:])}
		if schema, ok := candidate.(tool.SchemaProvider); ok {
			result = append(result, &schemaNativeTool{wrapped, schema})
		} else {
			result = append(result, wrapped)
		}
	}
	return filterAvailableTools(result, toolsFlagSet, parseToolListFromCLI(toolsFlag), parseToolListFromCLI(disallowedToolsFlag))
}

func formatReplacementTools(tools []tool.Tool) string {
	if len(tools) == 0 {
		return "No tools mounted."
	}
	lines := make([]string, len(tools))
	for i, t := range tools {
		lines[i] = t.Name() + " - " + t.Description()
	}
	return strings.Join(lines, "\n")
}
