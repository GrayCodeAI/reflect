package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/GrayCodeAI/reflect/internal/engine"
	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/spf13/cobra"
)

var missionRecoverCmd = &cobra.Command{
	Use:   "recover <mission-id> (--feature ID | --finish COMMIT)",
	Short: "Preview an unfinished checkout or save the reviewed draft on a new local branch",
	Args:  cobra.ExactArgs(1),
	RunE:  runMissionRecover,
}

func runMissionRecover(cmd *cobra.Command, args []string) error {
	ctx, stop := interruptible(cmd.Context())
	defer stop()
	feature, _ := cmd.Flags().GetString("feature")
	attempt, _ := cmd.Flags().GetInt("attempt")
	stat, _ := cmd.Flags().GetBool("stat")
	key, _ := cmd.Flags().GetString("save")
	finish := cmd.Flags().Changed("finish")
	if !finish && feature == "" {
		return errors.New("choose --feature ID from mission lineage")
	}
	if cmd.Flags().Changed("attempt") && attempt < 1 {
		return errors.New("attempts start at 1")
	}
	if cmd.Flags().Changed("save") && (key == "" || stat) {
		return errors.New("use --save PREVIEW_KEY without --stat")
	}
	m, err := readMission(args[0], false)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if engine.ProjectTrust(cwd).Blocked {
		return errors.New("review and trust the project before inspecting drafts with Git")
	}
	var d mission.Draft
	if finish {
		commit, _ := cmd.Flags().GetString("finish")
		d, err = m.FinishDraft(ctx, cwd, commit)
	} else {
		d, err = m.RecoverDraft(ctx, cwd, feature, attempt, stat, key)
	}
	if interrupted := interruptedBy(ctx); interrupted != nil {
		return interrupted
	}
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if finish {
		_, _ = fmt.Fprintf(out, "Confirmed the existing recovery branch %s at %s\n", d.Branch, d.Commit)
	} else if key == "" {
		_, _ = fmt.Fprintf(out, "Draft from %s · attempt %d · base %s\n%s\n", verifyloop.Redact(feature), d.Attempt, d.Base, d.Preview)
		_, _ = fmt.Fprintln(out, "Saving stores original contents in local Git, including non-ignored untracked files. Check for secrets and binary files before saving.")
		_, _ = fmt.Fprintf(out, "To save this version, repeat the preview command without --stat and add --save %s\n", d.Key)
		return nil
	} else {
		_, _ = fmt.Fprintf(out, "Saved %s at %s\n", d.Branch, d.Commit)
	}
	_, _ = fmt.Fprintf(out, "Review with reflect mission diff %s --recovery %s\n", m.ID, d.Commit)
	return nil
}

func init() {
	missionRecoverCmd.Flags().String("feature", "", "Feature with the retained checkout")
	missionRecoverCmd.Flags().Int("attempt", 0, "Select an earlier numbered attempt")
	missionRecoverCmd.Flags().Bool("stat", false, "Show only file statistics")
	missionRecoverCmd.Flags().String("save", "", "Save a preview key on a new recovery branch")
	missionRecoverCmd.Flags().String("finish", "", "Confirm a pending report for an already saved branch without rerunning the save")
	for _, option := range []string{"feature", "attempt", "stat", "save"} {
		missionRecoverCmd.MarkFlagsMutuallyExclusive("finish", option)
	}
	missionCmd.AddCommand(missionRecoverCmd)
}
