package cmd

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/theme"
)

// `reflect extensions consent` inspects, revokes, and re-approves the
// capability-set approvals recorded in the extension consent store.
// Revoking an ID makes the next load of that extension fail closed
// (headless) or prompt again (interactive TUI) until consent is renewed
// through activation/trust, an interactive approval, or
// `extensions consent approve <id>` (see extension_consent_approve.go).

var extensionsCmd = &cobra.Command{
	Use:   "extensions",
	Short: "Manage extensions and their recorded consent",
	Long: `Extensions (plugins, file hooks, settings MCP servers) load only
when their capability set matches the hash approved in the extension
consent store. Use 'reflect extensions consent' to list or revoke those
recorded approvals, and 'extensions consent approve <id>' to re-approve
an extension's current capability set (headless recovery).`,
}

var extensionsConsentCmd = &cobra.Command{
	Use:   "consent",
	Short: "List recorded extension consents (revoke/approve with 'consent revoke|approve <id>')",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return listExtensionConsents(cmd)
	},
}

var extensionsConsentListJSON bool

var extensionsConsentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List recorded extension consents",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return listExtensionConsents(cmd)
	},
}

type extensionConsentListEntry struct {
	ID         string `json:"id"`
	Hash       string `json:"hash"`
	ApprovedAt string `json:"approved_at"`
}

func listExtensionConsents(cmd *cobra.Command) error {
	records, err := extensionconsent.Open("").List()
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	if extensionsConsentListJSON {
		entries := make([]extensionConsentListEntry, 0, len(ids))
		for _, id := range ids {
			rec := records[id]
			entries = append(entries, extensionConsentListEntry{
				ID:         id,
				Hash:       rec.Hash,
				ApprovedAt: rec.ApprovedAt.Format("2006-01-02T15:04:05Z07:00"),
			})
		}
		out, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return fmt.Errorf("marshaling extension consents: %w", err)
		}
		cmd.Println(string(out))
		return nil
	}
	if len(ids) == 0 {
		cmd.Println(auditTint("No recorded extension consents.", textMuted))
		return nil
	}
	rows := make([][]string, 0, len(ids))
	for _, id := range ids {
		rec := records[id]
		rows = append(rows, []string{id, shortConsentHash(rec.Hash), rec.ApprovedAt.Format("2006-01-02 15:04")})
	}
	return theme.PrintTable(cmd.OutOrStdout(), []string{"ID", "HASH", "APPROVED_AT"}, rows)
}

var extensionsConsentRevokeCmd = &cobra.Command{
	Use:   "revoke <id>",
	Short: "Revoke the recorded consent for one extension ID",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		store := extensionconsent.Open("")
		records, err := store.List()
		if err != nil {
			return err
		}
		if _, ok := records[id]; !ok {
			return fmt.Errorf("no recorded extension consent for %q", id)
		}
		yes, _ := cmd.Flags().GetBool("yes")
		if !yes {
			ok, err := confirmDestructive(fmt.Sprintf("Revoke extension consent for %q? The extension will be withheld until consent is renewed.", id))
			if err != nil {
				return err
			}
			if !ok {
				cmd.Printf("%s\n", auditTint("Cancelled.", textMuted))
				return nil
			}
		}
		if err := store.Revoke(id); err != nil {
			return err
		}
		cmd.Printf("%s\n", auditTint(fmt.Sprintf("Revoked extension consent for %s. The extension will prompt or fail closed on next load until re-approved.", id), textPrimary))
		return nil
	},
}

func init() {
	extensionsConsentCmd.Flags().BoolVar(&extensionsConsentListJSON, "json", false, "output recorded consents as JSON")
	extensionsConsentListCmd.Flags().BoolVar(&extensionsConsentListJSON, "json", false, "output recorded consents as JSON")
	extensionsConsentRevokeCmd.Flags().Bool("yes", false, "confirm revoking the recorded consent")

	extensionsConsentCmd.AddCommand(extensionsConsentListCmd)
	extensionsConsentCmd.AddCommand(extensionsConsentRevokeCmd)
	extensionsCmd.AddCommand(extensionsConsentCmd)
	rootCmd.AddCommand(extensionsCmd)
}
