package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/rpc"
	"github.com/spf13/cobra"
)

var rpcCmd = &cobra.Command{
	Use:   "rpc",
	Short: "Run reflect as an RPC server over stdio (JSONL)",
	Long: "Run reflect as a long-lived RPC server controlled through JSON records\n" +
		"on stdin/stdout (Pi-style). Prompts in one project share a session.\n" +
		"Use get_state and cancel while a prompt runs. Each started prompt emits\n" +
		"one agent_settled event. Use stdout for protocol records and\n" +
		"stderr for diagnostics. Close stdin or send SIGINT/SIGTERM for an\n" +
		"orderly shutdown.",
	RunE: runRPC,
}

func init() {
	rootCmd.AddCommand(rpcCmd)
}

func runRPC(cmd *cobra.Command, _ []string) error {
	settings := reflectconfig.LoadSettings()
	newSession := newConfiguredReflectSessionFactory(settings, logger.New(io.Discard, logger.Error))

	factory := func(cwd string) (*engine.Session, error) {
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		abs, err := filepath.Abs(cwd)
		if err != nil {
			return nil, fmt.Errorf("rpc: resolve cwd %q: %w", cwd, err)
		}
		systemPrompt, err := buildSystemPromptWithOptions(abs, true, true)
		if err != nil {
			return nil, fmt.Errorf("rpc: build system prompt: %w", err)
		}
		// newConfiguredReflectSessionFactory takes (cwd, systemPrompt, modelOverride).
		return newSession(abs, systemPrompt, "")
	}

	ctx, stop := interruptible(cmd.Context())
	defer stop()
	return rpc.New(factory).ServeStdio(ctx)
}
