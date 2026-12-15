package cmd

import (
	"encoding/json"
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/sandbox/e2b"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

func profileSandbox(raw json.RawMessage) (sandbox.Config, error) {
	var cfg sandbox.Config
	if err := profile.Decode(raw, &cfg); err != nil {
		return cfg, err
	}
	// Shape-validate strictly (unknown mode/preset or off+preset is
	// SANDBOX_UNAVAILABLE); backend binary/platform availability is
	// enforced fail-closed at execution time in sandbox.Run.
	resolved, err := sandbox.ResolveConfig(cfg)
	if err != nil {
		return cfg, err
	}
	if !sandbox.Enabled(resolved) {
		return cfg, fmt.Errorf("choose a shell sandbox backend (docker, microsandbox, bwrap, seatbelt, os) and optionally a preset (read-only, workspace-write, full)")
	}
	return resolved, nil
}

func e2bShell(raw json.RawMessage) (*e2b.Shell, error) {
	var cfg e2b.Config
	if len(raw) > 0 {
		if err := profile.Decode(raw, &cfg); err != nil {
			return nil, err
		}
	}
	return e2b.New(cfg)
}

func validateE2BShell(raw json.RawMessage) error {
	_, err := e2bShell(raw)
	return err
}

// profileWorkspace is the harness-profile → Workspace seam (P1-6/G07).
// Minimal-invasive wiring: shell.sandbox/shell.e2b stay BashTool backends
// exactly as-is (profileShell below); the default/shell.settings shell maps
// to the v1 LocalWorkspace rooted at root. Docker/SSH Workspace impls are
// deferred — other shell choices return an honest error rather than a
// silently-wrong local workspace.
func profileWorkspace(plan profile.Plan, root string) (workspace.Workspace, error) {
	switch name := plan.Choice("shell"); name {
	case "", "shell.settings":
		return workspace.NewLocalAt(root)
	case "shell.sandbox":
		cfg, err := profileSandbox(plan.Config("shell"))
		if err != nil {
			return nil, err
		}
		return workspace.NewContainerWorkspace(root, cfg)
	default:
		return nil, fmt.Errorf("shell provider %q has no Workspace implementation yet (supported: shell.settings, shell.sandbox)", name)
	}
}

func profileShell(plan profile.Plan) (tool.BashTool, error) {
	switch name := plan.Choice("shell"); name {
	case "", "shell.settings":
		return tool.BashTool{}, nil
	case "shell.sandbox":
		cfg, err := profileSandbox(plan.Config("shell"))
		return tool.BashTool{Sandbox: cfg}, err
	case "shell.e2b":
		shell, err := e2bShell(plan.Config("shell"))
		if err != nil {
			return tool.BashTool{}, err
		}
		return tool.BashTool{Backend: shell.Run, IsolatedRemote: true}, nil
	default:
		catalog := nativeRegistry.Load()
		if catalog == nil || catalog.definitions[name].Shell == nil {
			return tool.BashTool{}, fmt.Errorf("shell provider %q unavailable", name)
		}
		return tool.BashTool{Backend: catalog.definitions[name].Shell}, nil
	}
}
