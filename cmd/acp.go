package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/GrayCodeAI/reflect/internal/acp"
	"github.com/GrayCodeAI/reflect/internal/attachment"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

var acpCmd = &cobra.Command{
	Use:   "acp",
	Short: "Run reflect as an Agent Client Protocol (ACP) server",
	Long: "Run reflect as an ACP server over stdio (JSON-RPC 2.0) so editors such as " +
		"Zed can drive it. Reflect implements ACP v1. Tool-permission prompts are " +
		"routed back to the client via session/request_permission, and clients can " +
		"change the mode, the model and the approval level of each session.",
	RunE: runACP,
}

func init() {
	rootCmd.AddCommand(acpCmd)
}

func runACP(cmd *cobra.Command, _ []string) error {
	settings := reflectconfig.LoadSettings()
	newSession := newConfiguredReflectSessionFactory(settings, logger.New(io.Discard, logger.Error))

	factory := func(cwd string) (*engine.Session, error) {
		plan, err := activeHarnessPlan()
		if err != nil {
			return nil, err
		}
		if plan.Choice("tools") != "tools.empty" || plan.Enabled("extensions.hooks") || plan.Enabled("extensions.commands") || plan.Enabled("extensions.skill-invocations") {
			if tr := engine.ProjectTrust(cwd); tr.Blocked {
				return nil, fmt.Errorf("cannot load workspace automation from untrusted folder %s (use reflect trust add)", tr.Path)
			}
		}
		systemPrompt, err := buildSystemPromptWithOptions(cwd, true, true)
		if err != nil {
			return nil, err
		}
		// stdout is the JSON-RPC channel; keep logs off it.
		return newSession(cwd, systemPrompt, "")
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Serve installs the extension-consent prompter for its lifetime, so a
	// capability change detected during a session build prompts via
	// session/request_permission instead of silently withholding the
	// extension (see internal/acp/consent.go).
	srv := acp.NewWorkspaceServer(factory)

	// Mount a durable attachment store for inline image admission, gated on
	// the resolved active model's vision support. When no deployment (or a
	// non-vision model) is configured, image capability stays false and the
	// server rejects image prompts rather than advertising support.
	store := attachment.NewFSStore(filepath.Join(storage.StateDir(), "attachments"))
	effectiveModel, _ := effectiveModelAndProvider(settings)
	srv.SetAttachmentStore(store, engine.ModelSupportsVision(effectiveModel))

	if plan, err := activeHarnessPlan(); err == nil && plan.Choice("tools") == "tools.standard" {
		srv.SetMCPLoader(loadClientMCP)
	}
	if usingRelayModel() {
		srv.SetModelSource(acpModels{settings})
	}

	return srv.ServeStdio(ctx)
}

// loadClientMCP connects to an MCP server the ACP client supplied.
func loadClientMCP(ctx context.Context, server acp.MCPServer) ([]tool.Tool, error) {
	if server.URL != "" {
		return defaultRegistryLoadRemoteMCPTools(ctx, server.Name, server.Type, server.URL, server.Headers, tool.MCPToolOptions{})
	}
	return defaultRegistryLoadMCPTools(ctx, server.Name, server.Command, tool.MCPToolOptions{Env: server.Env}, server.Args...)
}
