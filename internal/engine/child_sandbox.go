package engine

import (
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

// SetSandboxConfig installs an isolated per-session sandbox configuration for
// Bash commands (used by child sessions without mutating shared tools).
func (s *ToolService) SetSandboxConfig(cfg *sandbox.Config) {
	s.executionConfigMu.Lock()
	if cfg == nil {
		s.sandboxCfg = nil
	} else {
		copied := *cfg
		s.sandboxCfg = &copied
	}
	s.executionConfigMu.Unlock()
}

// SandboxConfig returns a copy of this ToolService's session-level sandbox
// override, or nil if none is set.
func (s *ToolService) SandboxConfig() *sandbox.Config {
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	if s.sandboxCfg == nil {
		return nil
	}
	copied := *s.sandboxCfg
	return &copied
}

// ResolveChildSandboxConfig resolves the effective sandbox configuration for a
// spawned subagent or child session:
//   - "off": clears per-child sandbox override (returns nil)
//   - "auto": enables ModeOS + PresetWorkspaceWrite when bwrap or seatbelt is available;
//     falls back to inherited if neither OS sandbox binary is present
//   - "os", "bwrap", "seatbelt", "docker", "microsandbox": fail-closed validation via sandbox.ValidateAvailable
//   - "": inherits parent's SandboxConfig
func ResolveChildSandboxConfig(requested string, inherited *sandbox.Config) (*sandbox.Config, error) {
	choice := strings.ToLower(strings.TrimSpace(requested))
	switch choice {
	case "":
		if inherited == nil {
			return nil, nil
		}
		copied := *inherited
		return &copied, nil
	case "off", "none", "false":
		return nil, nil
	case "auto":
		if sandbox.BwrapAvailable() || sandbox.SeatbeltAvailable() {
			cfg := sandbox.Config{
				Mode:   sandbox.ModeOS,
				Preset: sandbox.PresetWorkspaceWrite,
			}
			resolved, err := sandbox.ResolveConfig(cfg)
			if err != nil {
				return nil, err
			}
			return &resolved, nil
		}
		if inherited == nil {
			return nil, nil
		}
		copied := *inherited
		return &copied, nil
	case "os", "bwrap", "seatbelt", "docker", "microsandbox":
		cfg, err := sandbox.ParseSandboxSetting(choice, string(sandbox.PresetWorkspaceWrite))
		if err != nil {
			return nil, err
		}
		if err := sandbox.ValidateAvailable(cfg); err != nil {
			return nil, fmt.Errorf("child sandbox %q unavailable: %w", choice, err)
		}
		return &cfg, nil
	default:
		return nil, fmt.Errorf("%w: unknown child sandbox choice %q", sandbox.ErrSandboxUnavailable, requested)
	}
}

func configureChildSandbox(parent, sub *Session, requested string) error {
	if sub == nil || sub.Tools() == nil {
		return nil
	}
	var inherited *sandbox.Config
	if parent != nil && parent.Tools() != nil {
		inherited = parent.Tools().SandboxConfig()
	}
	cfg, err := ResolveChildSandboxConfig(requested, inherited)
	if err != nil {
		return err
	}
	sub.Tools().SetSandboxConfig(cfg)
	return nil
}
