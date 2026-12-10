package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

// consentID binds approval to one installation directory + plugin name, so a
// same-name copy in another scope cannot inherit a user-scope approval
// (mirrors preferencePath for activation state).
func consentID(dir, name string) string {
	clean, err := filepath.Abs(dir)
	if err != nil {
		clean = filepath.Clean(dir)
	}
	sum := sha256.Sum256([]byte(clean + "\x00" + name))
	return fmt.Sprintf("plugin:%s@%s", name, hex.EncodeToString(sum[:])[:12])
}

// PackageCapabilities is the consent capability set of a plugin package:
// every executable contribution the manifest declares. Env values are never
// included — only env key names (values may be secrets).
func PackageCapabilities(dir string, m *ManifestV2) []string {
	var caps []string
	if m != nil {
		caps = append(caps, "mode:"+m.Mode)
		if m.Entrypoint != "" {
			caps = append(caps, "entrypoint:"+m.Entrypoint)
		}
		for _, p := range m.Permissions {
			caps = append(caps, "permission:"+p)
		}
		for _, t := range m.Tools {
			line := "tool:" + t.Name + "=" + t.Command
			if len(t.Args) > 0 {
				line += " " + strings.Join(t.Args, " ")
			}
			caps = append(caps, line)
		}
		for _, h := range m.Hooks {
			caps = append(caps, "hook:"+h.Event+"="+h.Command)
		}
		for _, s := range m.Services {
			line := "service:" + s.Name + "=" + s.Command
			if len(s.Args) > 0 {
				line += " " + strings.Join(s.Args, " ")
			}
			caps = append(caps, line)
		}
		for _, dep := range m.Dependencies {
			caps = append(caps, "dependency:"+dep)
		}
		if m.Components != nil {
			for _, spec := range m.Components.MCP {
				caps = append(caps, mcpSpecCapability(spec))
			}
		}
		if m.HarnessBundle != "" {
			caps = append(caps, "harness_bundle:"+m.HarnessBundle)
		}
	}
	// The V1 manifest carries slash commands, hooks, and a bridge that the
	// V2 struct ignores; include them when readable.
	if v1, err := LoadManifest(dir); err == nil && v1 != nil {
		for _, c := range v1.Commands {
			caps = append(caps, "command:"+c.Name+"="+c.Script)
		}
		for _, h := range v1.Hooks {
			caps = append(caps, "hook:"+h.Event+"="+h.Command)
		}
		if v1.Bridge != nil {
			line := "bridge:" + v1.Bridge.Command
			if len(v1.Bridge.Args) > 0 {
				line += " " + strings.Join(v1.Bridge.Args, " ")
			}
			line += " envkeys=" + strings.Join(sortedKeys(v1.Bridge.Env), ",")
			caps = append(caps, line)
		}
	}
	if comps, err := DiscoverComponents(dir); err == nil && m == nil {
		for _, spec := range comps.MCPServers {
			caps = append(caps, mcpSpecCapability(spec))
		}
	}
	return caps
}

func mcpSpecCapability(spec MCPServerSpec) string {
	line := "mcp:" + spec.Name + "=" + spec.Command
	if len(spec.Args) > 0 {
		line += " " + strings.Join(spec.Args, " ")
	}
	if spec.URL != "" {
		line += " url=" + spec.URL
	}
	line += " envkeys=" + strings.Join(sortedKeys(spec.Env), ",")
	return line
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// consentCapsForPackage loads the manifest set for dir and returns its
// consent ID + capabilities. Best-effort: an unreadable manifest yields the
// V2 manifest passed in (or empty caps).
func consentCapsForPackage(dir string, m *ManifestV2) (string, []string) {
	if m == nil {
		if parsed, err := ParseManifestV2(dir); err == nil {
			m = parsed
		}
	}
	name := ""
	if m != nil {
		name = m.Name
	}
	if name == "" {
		name = filepath.Base(dir)
	}
	return consentID(dir, name), PackageCapabilities(dir, m)
}

// ConsentCapsForPackageDir returns the consent ID and capability set for
// the plugin package at dir, computed exactly as the loaders compute them
// (consentCapsForPackage with the manifest parsed from dir). Exported for
// the `reflect extensions consent approve` CLI, which re-approves the
// current capability set by ID; parity with gatePackageConsent is pinned by
// TestConsentCapsForPackageDirMatchesGate.
func ConsentCapsForPackageDir(dir string) (string, []string) {
	return consentCapsForPackage(dir, nil)
}

// gatePackageConsent enforces the consent store for one package at load
// time. baselineNew must only be true for packages already consented
// through activation state/trust (migration baseline in extensionconsent).
func gatePackageConsent(ctx context.Context, dir string, m *ManifestV2, baselineNew bool) error {
	id, caps := consentCapsForPackage(dir, m)
	return extensionconsent.Open("").Ensure(ctx, id, caps, extensionconsent.Policy{BaselineNew: baselineNew})
}

// approvePackageConsent records explicit user activation as consent.
func approvePackageConsent(dir string, m *ManifestV2) error {
	id, caps := consentCapsForPackage(dir, m)
	return extensionconsent.Open("").Approve(id, caps)
}
