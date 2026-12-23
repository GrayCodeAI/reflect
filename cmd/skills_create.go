package cmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/spf13/cobra"
)

// skillsCreateCmd proposes and persists a new skill from a description. It
// surfaces the auto-skill creation loop (Hermes-style) in the CLI: the model
// generates a SKILL.md, the name is extracted, and the skill is saved to user
// state — only after the P1-7/G23 gate (linter + interactive approval).
// Denied or lint-blocked skills are quarantined as drafts, not activated.
var skillsCreateYes bool

var skillsCreateCmd = &cobra.Command{
	Use:   "create <description>",
	Short: "Create a new skill from a description (LLM-generated, approval-gated)",
	Long:  "Ask the configured model to author a SKILL.md for the given description. The draft is linted and saved as an active skill only after you approve it interactively (or pass --yes); otherwise it is quarantined under skills/.quarantine/.",
	Args:  cobra.MinimumNArgs(1),
	RunE:  runSkillsCreate,
}

// confirmSkillSave prompts on in/out for activation approval. EOF or an
// unrecognised answer denies (fail closed).
func confirmSkillSave(in io.Reader, out io.Writer, name string) bool {
	_, _ = fmt.Fprintf(out, "Save skill %q as an active skill? [y/N] ", name)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

func runSkillsCreate(cmd *cobra.Command, args []string) error {
	desc := strings.Join(args, " ")
	settings, err := loadEffectiveSettings()
	if err != nil {
		return err
	}
	model, provider := effectiveModelAndProvider(settings, "")
	sess := newReflectSession(settings, provider, model, "You are a skill author.", tool.NewRegistry())

	prompt := plugin.BuildNewSkillPrompt(desc)
	resp, err := sess.Chat(context.Background(), []types.RelayMessage{
		{Role: "user", Content: prompt},
	}, types.ChatOptions{Model: model, MaxTokens: 4096})
	if err != nil {
		return fmt.Errorf("generate skill: %w", err)
	}
	content := strings.TrimSpace(resp.Content)
	if content == "" {
		return fmt.Errorf("model returned an empty skill definition")
	}
	name := plugin.ExtractSkillName(content)
	if name == "" {
		return fmt.Errorf("could not extract a skill name from the generated SKILL.md")
	}
	approve := func(plugin.SkillApprovalRequest) (bool, error) {
		if skillsCreateYes {
			return true, nil
		}
		return confirmSkillSave(cmd.InOrStdin(), cmd.OutOrStdout(), name), nil
	}
	result, err := plugin.SaveNewSkillGated(name, content, plugin.SkillGateOptions{
		Approve:         approve,
		RequireApproval: true,
		Source:          "skills create",
	})
	if err != nil {
		if result.Quarantined {
			return fmt.Errorf("%w (draft saved at %s; review it, fix it, then promote)", err, result.Path)
		}
		return err
	}
	fmt.Printf("Created skill %q at %s\n", name, result.Path)
	return nil
}

func init() {
	skillsCreateCmd.Flags().BoolVar(&skillsCreateYes, "yes", false, "skip the interactive approval prompt (still lint-gated)")
	skillsCmd.AddCommand(skillsCreateCmd)
}
