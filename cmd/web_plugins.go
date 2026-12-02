package cmd

import (
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/plugin"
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

// Use the same active tool bindings as the agent, including profile reloads.
func browserScheduleControls() daemon.BrowserScheduleControls {
	plan, err := activeHarnessPlan()
	if err != nil || plan.Choice("tools") != "tools.standard" {
		return daemon.BrowserScheduleControls{}
	}
	return daemon.BrowserScheduleControls{
		Create: plan.Enabled("tool.ScheduleCreate"), Remove: plan.Enabled("tool.ScheduleDelete"),
	}
}
