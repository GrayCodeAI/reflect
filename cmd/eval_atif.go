package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	reflectmod "github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/features/evalloop"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/spf13/cobra"
)

// --- `reflect eval export` ---

var evalExportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export a session (or evalloop transcript) as ATIF-v1.8 JSON",
	Long: `Export a Reflect session trajectory to ATIF (pinned exporter version ` + atif.PinnedVersion + `).

Examples:
  reflect eval export --session <session-id> --output trajectory.json
  reflect eval export --transcript ./transcript.json --output trajectory.json`,
	Args: cobra.NoArgs,
	RunE: runEvalExport,
}

var (
	exportSessionID      string
	exportTranscriptPath string
	exportOutputPath     string
	exportModel          string
)

func init() {
	evalExportCmd.Flags().StringVar(&exportSessionID, "session", "", "Session ID to export")
	evalExportCmd.Flags().StringVar(&exportTranscriptPath, "transcript", "", "Evalloop transcript.json (RelayMessage array) to export")
	evalExportCmd.Flags().StringVarP(&exportOutputPath, "output", "o", "", "Output file (default: stdout)")
	evalExportCmd.Flags().StringVar(&exportModel, "model", "", "Model name override (default: session/trial model)")
}

// --- `reflect eval import-seed` ---

var evalImportSeedCmd = &cobra.Command{
	Use:   "import-seed <trajectory.json>",
	Short: "Seed a new session from an ATIF trajectory (conversation only)",
	Long: `Load an ATIF trajectory into a new Reflect session.

Warning: ` + atif.WarningFilesNotRestored + `. Tool calls and messages are
restored; workspace files from the original run are not.`,
	Args: cobra.ExactArgs(1),
	RunE: runEvalImportSeed,
}

var (
	importSeedSessionID string
	importSeedModel     string
	importSeedProvider  string
)

func init() {
	evalImportSeedCmd.Flags().StringVar(&importSeedSessionID, "session-id", "", "New session ID (default: generated atif-<timestamp>)")
	evalImportSeedCmd.Flags().StringVar(&importSeedModel, "model", "", "Model for the seeded session (default: trajectory agent model)")
	evalImportSeedCmd.Flags().StringVar(&importSeedProvider, "provider", "", "Provider for the seeded session")
}

// --- `reflect eval regrade` ---

var evalRegradeCmd = &cobra.Command{
	Use:   "regrade <trial-dir>",
	Short: "Re-run the verifier on a recorded trial's artifacts (no agent)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		trial, err := evalloop.RegradeTrial(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		if err := enc.Encode(trial); err != nil {
			return err
		}
		if trial.Status != "passed" {
			return fmt.Errorf("regrade verdict: %s (%s)", trial.Status, trial.Detail)
		}
		return nil
	},
}

func runEvalExport(cmd *cobra.Command, _ []string) error {
	var (
		msgs             []types.RelayMessage
		sessionID        string
		modelName        string
		costUSD          *float64
		promptTokens     *int
		completionTokens *int
		cachedTokens     *int
		extra            map[string]any
	)
	switch {
	case exportSessionID != "" && exportTranscriptPath != "":
		return errors.New("specify only one of --session and --transcript")
	case exportSessionID != "":
		sess, err := session.Load(exportSessionID)
		if err != nil {
			return fmt.Errorf("load session: %w", err)
		}
		sessionID, modelName = sess.ID, sess.Model
		msgs = make([]types.RelayMessage, 0, len(sess.Messages))
		for _, m := range sess.Messages {
			msgs = append(msgs, types.RelayMessage{
				Role: m.Role, Content: m.Content, Thinking: m.Thinking,
				ContentParts: m.ContentParts, Images: m.Images,
				ToolUse: m.ToolUse, ToolResults: m.ToolResults,
			})
		}
		if sess.SpentUSD > 0 && !sess.Unpriced {
			costUSD = &sess.SpentUSD
		}
		if sess.PromptTokens > 0 {
			promptTokens = &sess.PromptTokens
		}
		if sess.CompletionTokens > 0 {
			completionTokens = &sess.CompletionTokens
		}
		if sess.CacheReadTokens > 0 {
			// Mirror the evalloop trial mapping (trial.go): ATIF
			// requires cached_tokens to be a subset of prompt_tokens
			// when both are set; a disjoint report goes to extra
			// instead of failing validation.
			if sess.PromptTokens == 0 || sess.CacheReadTokens <= sess.PromptTokens {
				cachedTokens = &sess.CacheReadTokens
			} else {
				extra = map[string]any{"reflect_cached_tokens": sess.CacheReadTokens}
			}
		}
		if sess.CacheWriteTokens > 0 {
			if extra == nil {
				extra = map[string]any{}
			}
			extra["reflect_cache_write_tokens"] = sess.CacheWriteTokens
		}
	case exportTranscriptPath != "":
		data, err := os.ReadFile(exportTranscriptPath)
		if err != nil {
			return fmt.Errorf("read transcript: %w", err)
		}
		if err := json.Unmarshal(data, &msgs); err != nil {
			return fmt.Errorf("decode transcript: %w", err)
		}
		sessionID = "transcript"
	default:
		return errors.New("specify --session <id> or --transcript <transcript.json>")
	}
	if exportModel != "" {
		modelName = exportModel
	}

	traj, err := atif.FromMessages(msgs, atif.ConvertOptions{
		SessionID: sessionID, AgentVersion: reflectmod.Version,
		ModelName: modelName, CostUSD: costUSD,
		PromptTokens: promptTokens, CompletionTokens: completionTokens,
		CachedTokens: cachedTokens, Extra: extra,
	})
	if err != nil {
		return err
	}
	data, err := atif.Marshal(traj)
	if err != nil {
		return err
	}
	if exportOutputPath == "" {
		_, err := cmd.OutOrStdout().Write(data)
		return err
	}
	if err := os.WriteFile(exportOutputPath, data, 0o600); err != nil {
		return fmt.Errorf("write ATIF export: %w", err)
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s trajectory (%d steps, %s) to %s\n",
		sessionID, len(traj.Steps), atif.PinnedVersion, exportOutputPath)
	return nil
}

func runEvalImportSeed(cmd *cobra.Command, args []string) error {
	data, err := os.ReadFile(args[0])
	if err != nil {
		return fmt.Errorf("read trajectory: %w", err)
	}
	traj, err := atif.Parse(data)
	if err != nil {
		return err
	}
	msgs, err := atif.ToMessages(traj)
	if err != nil {
		return err
	}

	newID := importSeedSessionID
	if newID == "" {
		newID = fmt.Sprintf("atif-%d", time.Now().Unix())
	}
	if err := session.ValidateID(newID); err != nil {
		return err
	}
	if _, err := session.Load(newID); err == nil {
		return fmt.Errorf("session %q already exists", newID)
	} else if !errors.Is(err, session.ErrNotFound) {
		// Load can fail for storage reasons unrelated to existence; only a
		// clean NotFound proves the ID is free. Surface anything else.
		// (Some storage backends wrap differently; ErrNotFound is canonical.)
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check new session ID: %w", err)
		}
	}

	modelName := importSeedModel
	if modelName == "" {
		modelName = traj.Agent.ModelName
	}
	sessMsgs := make([]session.Message, 0, len(msgs))
	for _, m := range msgs {
		sessMsgs = append(sessMsgs, session.Message{
			Role: m.Role, Content: m.Content, Thinking: m.Thinking,
			ContentParts: m.ContentParts, Images: m.Images,
			ToolUse: m.ToolUse, ToolResults: m.ToolResults,
		})
	}
	sess := &session.Session{
		ID: newID, Model: modelName, Provider: importSeedProvider,
		Agent: traj.Agent.Name, Messages: sessMsgs, CreatedAt: time.Now(),
	}
	if err := session.Save(sess); err != nil {
		return fmt.Errorf("save seeded session: %w", err)
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Seeded session %s from %s trajectory (%d messages)\n%s\n",
		newID, traj.SchemaVersion, len(sessMsgs), atif.WarningFilesNotRestored)
	return nil
}
