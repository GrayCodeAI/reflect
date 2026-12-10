package cmd

import (
	"os"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func browserInventory() (daemon.BrowserInventory, error) {
	var inventory daemon.BrowserInventory
	plan, err := activeHarnessPlan()
	if err != nil {
		return inventory, err
	}
	inventory.Profile = harnessName()
	runtime := invocationServices()
	for _, row := range plan.Rows() {
		if !row.Enabled || (plan.Choice("tools") != "tools.standard" && (strings.HasPrefix(row.ID, "tool.") || strings.HasPrefix(row.ID, "tools."))) {
			continue
		}
		if row.Kind == "service" && runtime != nil && !runtime.Active(row.ID) {
			continue
		}
		inventory.Bindings = append(inventory.Bindings, daemon.BrowserBinding{Slot: row.ID, Plugin: row.Plugin})
	}
	cwd, err := os.Getwd()
	if err != nil {
		return inventory, err
	}
	inventory.Packages, err = plugin.ActiveWebPackages(cwd, plan.Enabled("extensions.web"))
	return inventory, err
}

// Browser actions run on explicit operator input, outside model tool dispatch.
// Only offer an action when the native tool is selected without an argument
// restriction. A rule about a specific invocation cannot grant a blanket UI
// capability. Native tool aliases follow the same case-insensitive matching.
func browserToolAvailable(plan profile.Plan, t tool.Tool, settings config.Settings) bool {
	if plan.Choice("tools") != "tools.standard" || !plan.Enabled("tool."+t.Name()) {
		return false
	}
	denies := append(slices.Clone(settings.DisallowedTools), parseToolListFromCLI(disallowedToolsFlag)...)
	if slices.ContainsFunc(denies, func(spec string) bool { name, _ := permissions.SplitToolRule(spec); return toolNameMatches(t, name) }) {
		return false
	}
	if !toolsFlagSet {
		return true
	}
	allow := parseToolListFromCLI(toolsFlag)
	return containsDefaultTools(allow) || slices.ContainsFunc(allow, func(spec string) bool {
		name, pattern := permissions.SplitToolRule(spec)
		return (strings.TrimSpace(pattern) == "" || strings.TrimSpace(pattern) == "*") && toolNameMatches(t, name)
	})
}

func browserScheduleControls() daemon.BrowserScheduleControls {
	plan, err := activeHarnessPlan()
	if err != nil {
		return daemon.BrowserScheduleControls{}
	}
	settings := config.LoadSettings()
	return daemon.BrowserScheduleControls{
		Create: browserToolAvailable(plan, tool.ScheduleCreateTool{}, settings),
		Remove: browserToolAvailable(plan, tool.ScheduleDeleteTool{}, settings),
	}
}

func browserTerminalAccess() bool {
	plan, err := activeHarnessPlan()
	if err != nil || !localPTYShell(plan) {
		return false
	}
	settings := config.LoadSettings()
	return tool.LocalPTYAllowedForSetting(settings.Sandbox, settings.SandboxPreset) && browserToolAvailable(plan, tool.TerminalReadTool{}, settings) && browserToolAvailable(plan, tool.TerminalListTool{}, settings)
}
