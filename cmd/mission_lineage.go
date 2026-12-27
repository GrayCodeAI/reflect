package cmd

import (
	"errors"
	"fmt"
	"path/filepath"

	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/spf13/cobra"
)

func readMission(id string, allowDir bool) (*mission.Mission, error) {
	// An ID always names an archived mission. A same-named project
	// subdirectory must never substitute another report.
	if !mission.ValidMissionID(id) {
		if allowDir {
			return mission.LoadMission(id)
		}
		return nil, errors.New("expected an eight-character mission ID")
	}
	m, err := mission.LoadMission(filepath.Join(storage.StateDir(), "missions", id))
	if err != nil {
		return nil, err
	}
	if m.ID != id {
		return nil, errors.New("saved mission ID does not match the requested ID")
	}
	return m, nil
}

var missionLineageCmd = &cobra.Command{
	Use:   "lineage <mission-id-or-dir>",
	Short: "Inspect an active, interrupted or finished mission",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, err := readMission(args[0], true)
		if err != nil {
			return fmt.Errorf("load mission: %w", err)
		}
		_, _ = fmt.Fprint(cmd.OutOrStdout(), verifyloop.Redact(m.LineageMarkdown()))
		if mission.ValidMissionID(args[0]) {
			drafts, err := m.RecoveryHistory()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprint(cmd.OutOrStdout(), drafts)
			history, err := recheckHistory(args[0])
			if err != nil {
				return err
			}
			_, _ = fmt.Fprint(cmd.OutOrStdout(), history)
		}
		return nil
	},
}

var missionDiffCmd = &cobra.Command{
	Use:   "diff <mission-id>",
	Short: "Review the recorded commits without switching branches",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := interruptible(cmd.Context())
		defer stop()
		m, err := readMission(args[0], false)
		if err != nil {
			return err
		}
		feature, _ := cmd.Flags().GetString("feature")
		attempt, _ := cmd.Flags().GetInt("attempt")
		stat, _ := cmd.Flags().GetBool("stat")
		if cmd.Flags().Changed("attempt") && attempt < 1 {
			return errors.New("attempts start at 1")
		}
		var delta string
		if cmd.Flags().Changed("recovery") {
			commit, _ := cmd.Flags().GetString("recovery")
			delta, err = m.RecoveryDiff(ctx, ".", commit, stat)
		} else {
			delta, err = m.ReviewDiff(ctx, ".", feature, attempt, stat)
		}
		if interrupted := interruptedBy(ctx); interrupted != nil {
			return interrupted
		}
		if err != nil {
			return err
		}
		_, _ = fmt.Fprint(cmd.OutOrStdout(), delta)
		return nil
	},
}

func init() {
	missionDiffCmd.Flags().String("feature", "", "Inspect a single feature by ID")
	missionDiffCmd.Flags().Int("attempt", 0, "Compare this numbered attempt with its input (requires --feature)")
	missionDiffCmd.Flags().Bool("stat", false, "Show only the file summary")
	missionDiffCmd.Flags().String("recovery", "", "Select an exact saved recovery commit")
	missionDiffCmd.MarkFlagsMutuallyExclusive("recovery", "feature")
	missionDiffCmd.MarkFlagsMutuallyExclusive("recovery", "attempt")
	missionCmd.AddCommand(missionLineageCmd, missionDiffCmd)
}
