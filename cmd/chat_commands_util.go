package cmd

import (
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/features/taste"
	workspacefeature "github.com/GrayCodeAI/reflect/internal/features/workspace"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/system/staleness"
)

func gitOutput(args ...string) (string, error) {
	return workspacefeature.GitOutput(args...)
}

func branchSummary() string {
	return workspacefeature.BranchSummary()
}

func filesSummary() string {
	return workspacefeature.FilesSummary()
}

func additionalDirContext(dir string) (string, string, error) {
	return workspacefeature.AdditionalDirContext(dir)
}

func hasString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (m *chatModel) mcpSummary() string {
	var b strings.Builder
	servers := configuredStartupMCPServers(m.settings)
	configured := len(servers)
	if configured == 0 {
		b.WriteString("No MCP servers configured.")
	} else {
		b.WriteString(fmt.Sprintf("MCP servers configured: %d\n", configured))
		for _, server := range servers {
			command := server.command
			if server.isRemote() {
				command = server.url
			}
			b.WriteString(fmt.Sprintf("  %s: %s %s\n", server.name, command, strings.Join(server.args, " ")))
		}
	}
	if m.registry != nil {
		var toolNames []string
		for _, t := range m.registry.RelayTools() {
			if strings.HasPrefix(t.Name, "mcp__") {
				toolNames = append(toolNames, t.Name)
			}
		}
		if len(toolNames) > 0 {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("Connected MCP tools:\n  " + strings.Join(toolNames, "\n  "))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func sessionStats(sess *engine.Session, id string) string {
	return fmt.Sprintf("Session: %s\nMessages: %d\nModel: %s/%s\n%s",
		id, sess.MessageCount(), sess.Provider(), sess.Model(), sess.CostValue().Summary())
}

func hooksSummary(sess *engine.Session) string {
	names := sess.HookNames()
	if len(names) == 0 {
		return "No hooks. Put them in .reflect/hooks/ and trust the folder with /trust."
	}
	return "Hooks of this session:\n  " + strings.Join(names, "\n  ")
}

func pluginsSummary(rt *plugin.Runtime) string {
	if rt == nil {
		return "No plugins loaded."
	}
	plugins := rt.ListPlugins()
	if len(plugins) == 0 {
		return "No plugins installed."
	}
	var b strings.Builder
	b.WriteString("Installed plugins:\n")
	for _, p := range plugins {
		b.WriteString(fmt.Sprintf("  %s (%s)\n", p.Name, p.Version))
	}
	return b.String()
}

// tasteStoreForSession returns a taste store using the default location.
func tasteStoreForSession() (*taste.Store, error) {
	return taste.NewStore("")
}

// stalenessFormatReport formats stale rules for display.
func stalenessFormatReport(rules []staleness.StaleRule) string {
	return staleness.FormatReport(rules)
}

// truncatePromptPreview truncates a prompt to a preview string.
func truncatePromptPreview(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
