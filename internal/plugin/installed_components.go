package plugin

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
)

// InstalledComponents discovers only installed plugins in the existing,
// trust-gated scope order. A higher-priority plugin shadows the whole package.
func InstalledComponents(projectRoot string) []DiscoveredComponents {
	var out []DiscoveredComponents
	packages, err := installedPackages(projectRoot)
	if err != nil {
		slog.Warn("plugin components unavailable", "error", err)
		return nil
	}
	for _, p := range packages {
		if p.state == StateDisabled {
			continue
		}
		// Consent gate: a package whose capability set changed since
		// approval contributes no components (skills/hooks/MCP) this
		// session. BaselineNew covers user-scope installs and packages
		// consented before consent recording existed.
		if err := gatePackageConsent(context.Background(), p.dir, p.manifest, true); err != nil {
			slog.Warn("plugin components withheld pending extension consent", "plugin", p.manifest.Name, "error", err)
			continue
		}
		components, err := DiscoverComponents(p.dir)
		if err != nil {
			slog.Warn("plugin components unavailable", "plugin", p.manifest.Name, "error", err)
			continue
		}
		out = append(out, components)
	}

	return out
}

// InstalledMCPServers returns plugin contributions. Expansion is limited to
// explicit path tokens and never evaluates shell syntax or environment values.
// Env overrides are not supported by the host's MCP loader and fail closed.
func InstalledMCPServers(projectRoot string) []MCPServerSpec {
	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil
	}
	var out []MCPServerSpec
	for _, components := range InstalledComponents(root) {
		replace := strings.NewReplacer("${project_root}", root, "${project_name}", filepath.Base(root), "${plugin_root}", components.Root)
		for _, spec := range components.MCPServers {
			if len(spec.Env) > 0 {
				slog.Warn("plugin MCP env overrides are unsupported; skipping server", "server", spec.Name)
				continue
			}
			spec.Command = replace.Replace(spec.Command)
			args := make([]string, len(spec.Args))
			for i, arg := range spec.Args {
				args[i] = replace.Replace(arg)
			}
			spec.Args = args
			out = append(out, spec)
		}
	}
	return out
}
