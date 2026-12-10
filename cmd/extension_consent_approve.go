package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// `reflect extensions consent approve <id>` re-approves an extension's
// CURRENT capability set after explicit confirmation. It is the headless
// recovery path for a consent that changed (or was revoked): list shows the
// ID, revoke withholds it, approve records the hash the loaders will
// compute on next load. Capabilities are recomputed with the exact helpers
// the loaders gate with, so an approval here cannot drift from load time:
//
//   - hook:<abs path>   hooks.FileCapabilities (+ hooks.ConsentIDForFile)
//   - mcp:<name>        mcpServerCapabilities over global settings servers
//     (project settings strip MCP servers, so global settings are the
//     authoritative source the startup loader reads)
//   - plugin:<name>@<hashprefix>  plugin.ConsentCapsForPackageDir over the
//     plugin scope directories (managed, user, trusted project)

var extensionsConsentApproveCmd = &cobra.Command{
	Use:   "approve <id>",
	Short: "Re-approve the current capability set for one extension ID",
	Long: `Recompute the extension's current capability set (with the same
helpers the loaders gate with), show how it differs from the stored
approval, and record the current hash after confirmation.

Use --yes to confirm non-interactively (required headless, mirroring
'consent revoke --yes'); interactive use prompts instead. An ID whose
current hash already matches the stored approval is a no-op success.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		yes, _ := cmd.Flags().GetBool("yes")
		return approveExtensionConsent(cmd, args[0], yes)
	},
}

func approveExtensionConsent(cmd *cobra.Command, id string, yes bool) error {
	caps, source, err := resolveExtensionConsentCapabilities(id)
	if err != nil {
		return err
	}
	store := extensionconsent.Open("")
	status, rec, current, err := store.Check(id, caps)
	if err != nil {
		return err
	}

	cmd.Printf("%s (%s)\n", auditTint(id, textPrimary), auditTint(source, textMuted))
	switch status {
	case extensionconsent.StatusApproved:
		cmd.Printf("%s\n", auditTint(fmt.Sprintf("Already approved at the current capability hash %s; nothing to record.", shortConsentHash(current)), textMuted))
		return nil
	case extensionconsent.StatusChanged:
		cmd.Printf("Capabilities changed since approval: stored %s · current %s\n", shortConsentHash(rec.Hash), shortConsentHash(current))
	default: // StatusNew
		cmd.Printf("No recorded approval yet; current hash %s\n", shortConsentHash(current))
	}
	if len(caps) == 0 {
		cmd.Println("  (no capabilities declared)")
	}
	for i, line := range caps {
		if i >= maxConsentPromptCaps {
			cmd.Printf("  … and %d more\n", len(caps)-i)
			break
		}
		cmd.Println("  " + clipConsentLine(line))
	}

	if !yes {
		ok, err := confirmDestructive(fmt.Sprintf("Approve the current capability set for %q?", id))
		if err != nil {
			return err
		}
		if !ok {
			cmd.Printf("%s\n", auditTint("Cancelled.", textMuted))
			return nil
		}
	}
	if err := store.Approve(id, caps); err != nil {
		return err
	}
	cmd.Printf("%s\n", auditTint(fmt.Sprintf("Approved extension consent for %s (hash %s).", id, shortConsentHash(current)), textPrimary))
	return nil
}

// resolveExtensionConsentCapabilities recomputes the current capability set
// for a consent ID using the same helpers the loaders use, and reports where
// the extension was found.
func resolveExtensionConsentCapabilities(id string) ([]string, string, error) {
	switch {
	case strings.HasPrefix(id, "hook:"):
		path := strings.TrimPrefix(id, "hook:")
		if canonical := hooks.ConsentIDForFile(path); canonical != id {
			return nil, "", fmt.Errorf("hook consent ID %q is not canonical (expected %q); copy the exact ID from 'extensions consent list'", id, canonical)
		}
		data, err := os.ReadFile(path) // #nosec G304 -- path comes from the user's own consent store ID; read-only capability parse
		if err != nil {
			return nil, "", fmt.Errorf("read hook file for %q: %w", id, err)
		}
		caps, ok := hooks.FileCapabilities(data)
		if !ok {
			return nil, "", fmt.Errorf("hook file %s declares no command-hook capabilities to approve", path)
		}
		return caps, "hook file " + path, nil
	case strings.HasPrefix(id, "mcp:"):
		name := strings.TrimPrefix(id, "mcp:")
		for _, cfg := range reflectconfig.LoadGlobalSettings().MCPServers {
			if cfg.Name == name {
				return mcpServerCapabilities(cfg), "settings MCP server " + name, nil
			}
		}
		return nil, "", fmt.Errorf("no MCP server named %q in global settings (%s); project settings cannot declare consent-gated MCP servers", name, storage.SettingsPath())
	case strings.HasPrefix(id, "plugin:"):
		cwd, _ := os.Getwd()
		var roots []string
		for _, scopeDir := range plugin.DiscoverScopeDirs(cwd) {
			roots = append(roots, scopeDir.Path)
			entries, err := os.ReadDir(scopeDir.Path)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				dir := filepath.Join(scopeDir.Path, e.Name())
				pid, caps := plugin.ConsentCapsForPackageDir(dir)
				if pid == id {
					return caps, "plugin package " + dir, nil
				}
			}
		}
		return nil, "", fmt.Errorf("plugin consent ID %q not found under the plugin scope directories %v", id, roots)
	default:
		return nil, "", fmt.Errorf("unsupported extension consent ID %q: expected a hook:, mcp:, or plugin: ID from 'extensions consent list'", id)
	}
}

func init() {
	extensionsConsentApproveCmd.Flags().Bool("yes", false, "confirm approving the current capability set")
	extensionsConsentCmd.AddCommand(extensionsConsentApproveCmd)
}
