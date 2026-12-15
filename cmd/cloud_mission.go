package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/platform/cloud"
	"github.com/spf13/cobra"
)

func randomOpaqueID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func newCloudMissionCmd() *cobra.Command {
	missionCmd := &cobra.Command{
		Use:   "mission",
		Short: "Sync live Mission Control heartbeats and attention items with GrayCode Cloud",
	}

	hbCmd := &cobra.Command{
		Use:   "heartbeat",
		Short: "Send a live session progress heartbeat to GrayCode Cloud Mission Control",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, cfg, err := loadCloudClient()
			if err != nil {
				return err
			}
			sessionID, _ := cmd.Flags().GetString("session")
			title, _ := cmd.Flags().GetString("title")
			phase, _ := cmd.Flags().GetString("phase")
			progress, _ := cmd.Flags().GetInt("progress")
			waiting, _ := cmd.Flags().GetBool("waiting")
			if strings.TrimSpace(sessionID) == "" {
				return fmt.Errorf("--session is required")
			}
			hb := cloud.MissionHeartbeat{
				SessionID:           sessionID,
				ProjectID:           cfg.ProjectID,
				MissionTitle:        title,
				CurrentPhase:        phase,
				WaitingForAttention: &waiting,
			}
			if cmd.Flags().Changed("progress") {
				hb.ProgressPercent = &progress
			}
			if err := client.SendMissionHeartbeat(cmd.Context(), hb); err != nil {
				return err
			}
			cmd.Println(auditTint("Mission heartbeat synced to GrayCode Cloud.", doneGreen))
			return nil
		},
	}
	hbCmd.Flags().String("session", "", "Cloud session ID")
	hbCmd.Flags().String("title", "", "Mission title")
	hbCmd.Flags().String("phase", "", "Current execution phase")
	hbCmd.Flags().Int("progress", 0, "Progress percentage (0-100)")
	hbCmd.Flags().Bool("waiting", false, "Mark session as waiting for operator attention")

	attnCmd := &cobra.Command{
		Use:   "attention",
		Short: "Push an operator attention item to GrayCode Cloud Mission Control",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, cfg, err := loadCloudClient()
			if err != nil {
				return err
			}
			itemID, _ := cmd.Flags().GetString("id")
			sessionID, _ := cmd.Flags().GetString("session")
			kind, _ := cmd.Flags().GetString("kind")
			severity, _ := cmd.Flags().GetString("severity")
			title, _ := cmd.Flags().GetString("title")
			summary, _ := cmd.Flags().GetString("summary")
			question, _ := cmd.Flags().GetString("question")
			if strings.TrimSpace(itemID) == "" {
				itemID = randomOpaqueID("attn")
			}
			if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(title) == "" || strings.TrimSpace(summary) == "" {
				return fmt.Errorf("--session, --title, and --summary are required")
			}
			if err := client.UpsertAttentionItem(cmd.Context(), cloud.AttentionUpsert{
				ItemID:    itemID,
				ProjectID: cfg.ProjectID,
				SessionID: sessionID,
				Kind:      kind,
				Severity:  severity,
				Title:     title,
				Summary:   summary,
				Question:  question,
			}); err != nil {
				return err
			}
			cmd.Printf("Synced attention item %s to GrayCode Cloud.\n", itemID)
			return nil
		},
	}
	attnCmd.Flags().String("id", "", "Opaque attention item ID (auto-generated when omitted)")
	attnCmd.Flags().String("session", "", "Cloud session ID")
	attnCmd.Flags().String("kind", "approval", "Kind: waiting, blocked, approval, ready, failed, question")
	attnCmd.Flags().String("severity", "warning", "Severity: info, warning, critical")
	attnCmd.Flags().String("title", "", "Short attention item title")
	attnCmd.Flags().String("summary", "", "Attention item details")
	attnCmd.Flags().String("question", "", "Optional question for the operator")

	pollCmd := &cobra.Command{
		Use:   "poll <session-id>",
		Short: "Poll operator attention resolutions from GrayCode Cloud for a session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, err := loadCloudClient()
			if err != nil {
				return err
			}
			items, err := client.PollSessionAttention(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			b, err := json.MarshalIndent(items, "", "  ")
			if err != nil {
				return err
			}
			cmd.Println(string(b))
			return nil
		},
	}

	missionCmd.AddCommand(hbCmd, attnCmd, pollCmd)
	return missionCmd
}

func newCloudMockupCmd() *cobra.Command {
	mockupCmd := &cobra.Command{
		Use:   "mockup",
		Short: "Publish interactive HTML spec mockups to GrayCode Cloud review links",
	}

	publishCmd := &cobra.Command{
		Use:   "publish <spec-slug> [filename]",
		Short: "Upload a read-only interactive HTML mockup snapshot to GrayCode Cloud",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, cfg, err := loadCloudClient()
			if err != nil {
				return err
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			slug := strings.TrimSpace(args[0])
			filename := "index.html"
			if len(args) > 1 && strings.TrimSpace(args[1]) != "" {
				filename = args[1]
			}
			variant, _ := cmd.Flags().GetString("variant")
			sessionID, _ := cmd.Flags().GetString("session")
			snapshotID, _ := cmd.Flags().GetString("id")
			if strings.TrimSpace(snapshotID) == "" {
				snapshotID = randomOpaqueID("snap")
			}

			mockupsDir := filepath.Join(cwd, ".reflect", "specs", slug, "mockups")
			bundle, err := mockup.BuildReviewSnapshot(slug, mockupsDir, filename, variant, nil)
			if err != nil {
				return err
			}
			pub, err := client.PublishMockupSnapshot(cmd.Context(), cloud.MockupSnapshotUpload{
				SnapshotID:        snapshotID,
				ProjectID:         cfg.ProjectID,
				SessionID:         sessionID,
				SpecSlug:          bundle.SpecSlug,
				Name:              bundle.Name,
				Variant:           bundle.Variant,
				HTMLContent:       bundle.HTMLContent,
				PreviewPNGDataURI: bundle.PreviewPNGDataURI,
				VerifyReport:      bundle.VerifyReport,
			})
			if err != nil {
				return err
			}
			cmd.Printf("Published mockup review snapshot %s (%s)\nReview URL: https://graycodeai.com%s\n",
				pub.ID, pub.HTMLSHA256[:12], pub.ReviewPath)
			return nil
		},
	}
	publishCmd.Flags().String("variant", "", "Optional variant label (e.g. desktop, mobile)")
	publishCmd.Flags().String("session", "", "Optional Cloud session ID")
	publishCmd.Flags().String("id", "", "Optional explicit snapshot ID")

	mockupCmd.AddCommand(publishCmd)
	return mockupCmd
}

func init() {
	cloudCmd.AddCommand(newCloudMissionCmd(), newCloudMockupCmd())
}
