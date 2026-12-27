package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/snapshot"
	"github.com/spf13/cobra"
)

var snapshotJSON bool

func (m chatModel) handleSnapshot(text string) (tea.Model, tea.Cmd) {
	parts := strings.Fields(text)
	op, arg := "list", ""
	if len(parts) > 1 {
		op = parts[1]
	}
	if len(parts) > 2 {
		arg = strings.Join(parts[2:], " ")
	}
	dir := m.session.WorkingDir()
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if plan := mountedHarness.Load(); plan != nil && plan.Choice("tools") == "tools.ssh" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "File snapshots are available in local workspaces only."})
		return m, nil
	}
	return m.startLocalOperation("Snapshot · "+op, func(ctx context.Context) ([]displayMsg, error) {
		result, err := fileSnapshot(ctx, dir, op, arg)
		return []displayMsg{{role: "system", content: result}}, err
	})
}

func fileSnapshot(ctx context.Context, dir, op, arg string) (string, error) {
	t := snapshot.New(dir)
	if err := t.InitCtx(ctx); err != nil {
		return "", err
	}
	switch op {
	case "create", "save":
		if arg == "" {
			arg = "manual checkpoint"
		}
		hash, err := t.TrackCtx(ctx, arg)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("File checkpoint %s · /snapshot diff %s · /snapshot restore %s\nIgnored files and external effects are outside this checkpoint.", hash, hash, hash), nil
	case "list", "ls":
		history, err := t.HistoryCtx(ctx, 15)
		if err != nil {
			return "", err
		}
		if len(history) == 0 {
			return "No file snapshots yet. Use /checkpoint before your next task.", nil
		}
		var b strings.Builder
		b.WriteString("Recent file snapshots\n")
		for _, entry := range history {
			fmt.Fprintf(&b, "  %s  %s  %s\n", entry.Hash, entry.Timestamp.Format("2006-01-02 15:04"), entry.Message)
		}
		b.WriteString("/snapshot diff <hash> · /snapshot restore <hash>")
		return b.String(), nil
	case "restore":
		backup, err := t.RestoreCtx(ctx, arg)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Restored %s. To undo this restore, run /snapshot restore %s.", arg, backup), nil
	case "diff":
		changes, err := t.ChangesCtx(ctx, arg)
		if err != nil {
			return "", err
		}
		if len(changes) == 0 {
			return "No changes since " + arg + ".", nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Changes since %s\n", arg)
		for _, d := range changes {
			fmt.Fprintf(&b, "  %s  +%d -%d  %s\n", d.Status, d.Additions, d.Deletions, d.File)
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("usage: /snapshot [create [label]|list|diff <hash>|restore <hash>]")
	}
}

// CLI subcommand

var snapshotCmd = &cobra.Command{
	Use:   "snapshot",
	Short: "Manage local file checkpoints",
	Long:  "Create, compare and restore local file snapshots. Ignored files and external effects are outside these checkpoints.",
}

var snapshotCreateCmd = &cobra.Command{
	Use: "create [label]", Short: "Save a local file checkpoint without calling a model",
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		ctx, stop := interruptible(cmd.Context())
		defer stop()
		t := snapshot.New(cwd)
		if err := t.InitCtx(ctx); err != nil {
			return err
		}
		hash, err := t.TrackCtx(ctx, strings.Join(args, " "))
		if err != nil {
			return err
		}
		cmd.Println(hash)
		return nil
	},
}

var snapshotListCmd = &cobra.Command{
	Use:   "list",
	Short: "List recent snapshots",
	RunE: func(command *cobra.Command, _ []string) error {
		cwd, _ := os.Getwd()
		t := snapshot.New(cwd)
		ctx, stop := interruptible(command.Context())
		defer stop()
		if err := t.InitCtx(ctx); err != nil {
			return err
		}
		history, err := t.HistoryCtx(ctx, 20)
		if err != nil {
			return err
		}
		if len(history) == 0 {
			if snapshotJSON {
				fmt.Println("[]")
			} else {
				fmt.Println(auditTint("No snapshots yet.", textMuted))
			}
			return nil
		}
		if snapshotJSON {
			out, err := json.MarshalIndent(history, "", "  ")
			if err != nil {
				return fmt.Errorf("marshaling snapshots: %w", err)
			}
			fmt.Println(string(out))
			return nil
		}
		for _, p := range history {
			fmt.Printf("%s  %s  %s\n", auditTint(p.Hash, textPrimary), auditTint(p.Timestamp.Format("2006-01-02 15:04:05"), textMuted), auditTint(p.Message, textPrimary))
		}
		return nil
	},
}

var snapshotRestoreCmd = &cobra.Command{
	Use:   "restore <hash>",
	Short: "Restore files to a snapshot",
	Args:  cobra.ExactArgs(1),
	RunE: func(command *cobra.Command, args []string) error {
		cwd, _ := os.Getwd()
		t := snapshot.New(cwd)
		ctx, stop := interruptible(command.Context())
		defer stop()
		if err := t.InitCtx(ctx); err != nil {
			return err
		}
		backup, err := t.RestoreCtx(ctx, args[0])
		if err != nil {
			return err
		}
		fmt.Printf("%s\n%s\n", auditTint("Restored to snapshot ", doneGreen)+auditTint(args[0], textPrimary), auditTint("Undo with reflect snapshot restore "+backup, textMuted))
		return nil
	},
}

var snapshotDiffCmd = &cobra.Command{
	Use:   "diff <hash>",
	Short: "Show changes since a snapshot",
	Args:  cobra.ExactArgs(1),
	RunE: func(command *cobra.Command, args []string) error {
		cwd, _ := os.Getwd()
		t := snapshot.New(cwd)
		ctx, stop := interruptible(command.Context())
		defer stop()
		if err := t.InitCtx(ctx); err != nil {
			return err
		}
		diffs, err := t.ChangesCtx(ctx, args[0])
		if err != nil {
			return err
		}
		if len(diffs) == 0 {
			if snapshotJSON {
				fmt.Println("[]")
			} else {
				fmt.Println(auditTint("No changes.", textMuted))
			}
			return nil
		}
		if snapshotJSON {
			out, err := json.MarshalIndent(diffs, "", "  ")
			if err != nil {
				return fmt.Errorf("marshaling diffs: %w", err)
			}
			fmt.Println(string(out))
			return nil
		}
		for _, d := range diffs {
			statusColor := warnAmber
			switch d.Status {
			case "added":
				statusColor = doneGreen
			case "deleted":
				statusColor = errorCoral
			}
			fmt.Printf("%s  %s  %s\n", auditTint(d.Status, statusColor), auditTint(fmt.Sprintf("+%d -%d", d.Additions, d.Deletions), textMuted), auditTint(d.File, textPrimary))
		}
		return nil
	},
}

func init() {
	snapshotCmd.AddCommand(snapshotCreateCmd, snapshotListCmd)
	snapshotCmd.AddCommand(snapshotRestoreCmd)
	snapshotCmd.AddCommand(snapshotDiffCmd)
	snapshotListCmd.Flags().BoolVar(&snapshotJSON, "json", false, "output as JSON")
	snapshotDiffCmd.Flags().BoolVar(&snapshotJSON, "json", false, "output as JSON")
}
