package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/spf13/cobra"
)

// `reflect skills quarantine` surfaces the drafts the auto-skill gate
// (plugin.SaveNewSkillGated) leaves inert under
// <state>/skills/.quarantine/: blocked skills were previously only
// promotable by hand-moving files. Promotion re-lints and requires
// the same approval as a fresh gated save — interactive prompt, or
// --yes; a headless run without --yes never auto-promotes.

var skillsQuarantineCmd = &cobra.Command{
	Use:   "quarantine",
	Short: "List, promote, or remove quarantined skill drafts",
	Long:  "Manage skill drafts quarantined by the auto-skill gate (lint-blocked or approval-denied SKILL.md files under skills/.quarantine/). Promotion re-lints the draft and requires approval, exactly like a fresh gated save.",
	RunE: func(cmd *cobra.Command, args []string) error {
		return printQuarantinedSkills(cmd.OutOrStdout(), false)
	},
}

var skillsQuarantineListCmd = &cobra.Command{
	Use:   "list",
	Short: "List quarantined skill drafts",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		jsonOut, _ := cmd.Flags().GetBool("json")
		return printQuarantinedSkills(cmd.OutOrStdout(), jsonOut)
	},
}

var skillsQuarantinePromoteCmd = &cobra.Command{
	Use:   "promote <name>",
	Short: "Promote a quarantined skill draft to an active skill",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		yes, _ := cmd.Flags().GetBool("yes")
		jsonOut, _ := cmd.Flags().GetBool("json")
		path, err := promoteQuarantinedSkillCLI(args[0], yes, CanPrompt(), cmd.InOrStdin(), cmd.OutOrStdout())
		if err != nil {
			if path != "" {
				return fmt.Errorf("%w (draft left at %s)", err, path)
			}
			return err
		}
		if jsonOut {
			return writeQuarantineJSON(cmd.OutOrStdout(), quarantinePromoteJSON{
				Name:     args[0],
				Path:     path,
				Promoted: true,
			})
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Promoted quarantined skill %q to %s\n", args[0], path)
		return nil
	},
}

var skillsQuarantineRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove a quarantined skill draft",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		yes, _ := cmd.Flags().GetBool("yes")
		jsonOut, _ := cmd.Flags().GetBool("json")
		// Capture the draft identity before removal for the JSON
		// result; a lookup miss here surfaces as the removal error.
		name, draftPath := args[0], ""
		if _, p, err := plugin.ReadQuarantinedSkill(args[0]); err == nil {
			draftPath = p
			name = filepath.Base(filepath.Dir(p))
		}
		removed, err := removeQuarantinedSkillCLI(args[0], yes, confirmDestructive)
		if err != nil {
			return err
		}
		if jsonOut {
			return writeQuarantineJSON(cmd.OutOrStdout(), quarantineRemoveJSON{
				Name:    name,
				Path:    draftPath,
				Removed: removed,
			})
		}
		if !removed {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), auditTint("Cancelled.", textMuted))
			return nil
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", auditTint("Removed quarantined skill draft "+args[0]+".", textPrimary))
		return nil
	},
}

// quarantinePromoteJSON is the --json result shape for
// `skills quarantine promote` (path is the activated skill's path).
type quarantinePromoteJSON struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Promoted bool   `json:"promoted"`
}

// quarantineRemoveJSON is the --json result shape for
// `skills quarantine remove`, mirroring the list record's name/path
// for the draft that was (or, when declined, was not) removed. Path is
// empty when no draft was found under the requested name.
type quarantineRemoveJSON struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Removed bool   `json:"removed"`
}

// writeQuarantineJSON emits v as indented JSON, the same shape list
// uses.
func writeQuarantineJSON(out io.Writer, v interface{}) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, string(data))
	return nil
}

// printQuarantinedSkills renders the quarantine list (text or JSON)
// to out.
func printQuarantinedSkills(out io.Writer, jsonOut bool) error {
	drafts, err := plugin.ListQuarantinedSkills()
	if err != nil {
		return err
	}
	if jsonOut {
		if drafts == nil {
			drafts = []plugin.QuarantinedSkill{}
		}
		data, err := json.MarshalIndent(drafts, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	_, _ = fmt.Fprint(out, formatQuarantinedSkills(drafts))
	return nil
}

// formatQuarantinedSkills renders one line per draft: name, draft
// path, staged time (the draft's mtime), and the quarantine reason.
// The reason is the one recorded in the draft's meta.json sidecar
// when present (with its source, when recorded); legacy drafts
// without a sidecar carry the live-recomputed reason. A draft with
// neither is lint-clean and labelled as awaiting approval instead of
// inventing a history.
func formatQuarantinedSkills(drafts []plugin.QuarantinedSkill) string {
	if len(drafts) == 0 {
		return "No quarantined skills.\n"
	}
	out := ""
	for _, d := range drafts {
		staged := "unknown"
		if !d.StagedAt.IsZero() {
			staged = d.StagedAt.Format(time.RFC3339)
		}
		reason := d.Reason
		if reason == "" && d.ReasonKind != "" {
			reason = string(d.ReasonKind)
		}
		if reason == "" {
			reason = "lint-clean (awaiting approval)"
		}
		if d.Source != "" {
			reason += fmt.Sprintf(" (source: %s)", d.Source)
		}
		out += fmt.Sprintf("%s  %s  staged %s  %s\n", d.Name, d.Path, staged, reason)
	}
	return out
}

// promoteQuarantinedSkillCLI promotes a draft behind the same gate
// as plugin.SaveNewSkillGated: PromoteQuarantinedSkillGated re-lints
// first (a lint failure refuses before any prompt), then seeks
// approval. Approval comes from --yes, or — only when the run can
// prompt interactively (canPrompt, i.e. CanPrompt()) — from a
// confirmSkillSave prompt on in/out. A headless run without --yes
// returns an approver error, so the draft stays quarantined and
// nothing is auto-promoted.
func promoteQuarantinedSkillCLI(name string, yes, canPrompt bool, in io.Reader, out io.Writer) (string, error) {
	approve := func(plugin.SkillApprovalRequest) (bool, error) {
		if yes {
			return true, nil
		}
		if !canPrompt {
			return false, fmt.Errorf("non-interactive session: pass --yes to approve promotion of %q", name)
		}
		return confirmSkillSave(in, out, name), nil
	}
	result, err := plugin.PromoteQuarantinedSkillGated(name, plugin.SkillGateOptions{
		Approve:         approve,
		RequireApproval: true,
		Source:          "skills quarantine promote",
	})
	if err != nil {
		return result.Path, err
	}
	return result.Path, nil
}

// removeQuarantinedSkillCLI deletes a draft. Without yes it seeks
// confirmation through confirm (confirmDestructive in the real
// command, which fails closed when non-interactive); declined
// confirmation reports (false, nil) so the caller can print
// "Cancelled." like `skills remove`.
func removeQuarantinedSkillCLI(name string, yes bool, confirm func(prompt string) (bool, error)) (bool, error) {
	if !yes {
		ok, err := confirm(fmt.Sprintf("Remove quarantined skill draft %q?", name))
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	if err := plugin.RemoveQuarantinedSkill(name); err != nil {
		return false, err
	}
	return true, nil
}

func init() {
	skillsQuarantineListCmd.Flags().Bool("json", false, "output as JSON")
	skillsQuarantinePromoteCmd.Flags().Bool("yes", false, "approve promotion without the interactive prompt (still lint-gated)")
	skillsQuarantinePromoteCmd.Flags().Bool("json", false, "output as JSON")
	skillsQuarantineRemoveCmd.Flags().Bool("yes", false, "confirm removing the quarantined draft")
	skillsQuarantineRemoveCmd.Flags().Bool("json", false, "output as JSON")

	skillsQuarantineCmd.AddCommand(skillsQuarantineListCmd)
	skillsQuarantineCmd.AddCommand(skillsQuarantinePromoteCmd)
	skillsQuarantineCmd.AddCommand(skillsQuarantineRemoveCmd)
	skillsCmd.AddCommand(skillsQuarantineCmd)
}
