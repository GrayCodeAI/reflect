package cmd

import (
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// sandboxSubcommand reports and toggles sandboxed tool execution.
type sandboxSubcommand struct{}

func (c *sandboxSubcommand) Name() string      { return "sandbox" }
func (c *sandboxSubcommand) Aliases() []string { return nil }
func (c *sandboxSubcommand) Description() string {
	return "show sandbox status (Mirror-style isolated execution)"
}
func (c *sandboxSubcommand) Usage() string { return "/sandbox" }

func (c *sandboxSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	s := config.LoadSettings()
	mode := s.Sandbox
	preset := s.SandboxPreset
	if envMode := os.Getenv("REFLECT_SANDBOX"); envMode != "" {
		mode = envMode
	}
	if envPreset := os.Getenv("REFLECT_SANDBOX_PRESET"); envPreset != "" {
		preset = envPreset
	}
	cfg, err := sandbox.ParseSandboxSetting(mode, preset)
	status := "off (host execution)"
	if err != nil {
		// A requested sandbox that cannot be parsed cannot be enforced:
		// say so instead of reporting a misleading on/off state. Bash
		// execution fails closed with SANDBOX_UNAVAILABLE.
		status = fmt.Sprintf("unavailable (%v) — requested sandbox cannot be enforced; shell execution will be refused", err)
		cfg.Image = os.Getenv("REFLECT_SANDBOX_IMAGE")
	} else if sandbox.Enabled(cfg) {
		status = "on (" + string(cfg.Mode) + ", preset " + string(cfg.Preset) + ")"
		if availErr := sandbox.ValidateAvailable(cfg); availErr != nil {
			status += fmt.Sprintf("\nWARNING: %v — shell execution will fail closed (SANDBOX_UNAVAILABLE)", availErr)
		}
	}
	available := func(ok bool) string {
		if ok {
			return "available"
		}
		return "not found"
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf(
		"Sandbox: %s\nDocker: %s\nMicrosandbox (msb): %s\nBwrap: %s\nSeatbelt (sandbox-exec): %s\n\nTo enable, set \"sandbox\": \"docker\" in %s and optionally \"sandbox_preset\": \"read-only\"|\"workspace-write\"|\"full\",\nor export REFLECT_SANDBOX=docker|microsandbox|bwrap|seatbelt|os|<preset>|<mode>:<preset> (and optionally REFLECT_SANDBOX_IMAGE, REFLECT_SANDBOX_PRESET). Default is off (host execution); presets are opt-in.",
		status, available(sandbox.DockerAvailable()), available(sandbox.MicrosandboxAvailable()), available(sandbox.BwrapAvailable()), available(sandbox.SeatbeltAvailable()), storage.SettingsPath(),
	)})
	return m, nil
}

func init() {
	subcommandRegistry.Register(&sandboxSubcommand{})
}
