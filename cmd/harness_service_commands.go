package cmd

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func handlePluginServices(m *chatModel, args []string, _ string) (tea.Model, tea.Cmd) {
	message := displayMsg{role: "system"}
	if len(args) == 0 {
		message.content = pluginsSummary(m.pluginRuntime)
	} else if !harnessEnabled("slash.plugins") {
		// /plugin is also a separately selectable legacy command. It must
		// not bypass a profile that disabled the service-management command.
		message = displayMsg{role: "error", content: "Command disabled by harness profile: /plugins"}
	} else {
		var err error
		message.content, err = livePluginServices(args)
		if err != nil {
			message = displayMsg{role: "error", content: err.Error()}
		}
	}
	m.messages = append(m.messages, message)
	return m, nil
}

func livePluginServices(args []string) (string, error) {
	if len(args) != 0 && (args[0] == "reload" || args[0] == "realms") {
		return managePluginRealm(args)
	}
	list := len(args) == 1 && args[0] == "services"
	if !list && (len(args) != 2 || args[0] != "unload") {
		return "", fmt.Errorf("use /plugins services, /plugins unload ID, /plugins reload ID [--cascade] or /plugins realms")
	}
	runtime, plan := invocationServices(), mountedHarness.Load()
	if runtime == nil || plan == nil {
		if list {
			return "No harness services are active.", nil
		}
		return "", fmt.Errorf("no harness services are active")
	}
	rows := plan.Rows()
	if list {
		var lines []string
		for _, row := range rows {
			if row.Kind == "service" && runtime.Active(row.ID) {
				lines = append(lines, fmt.Sprintf("  %s (%s)", row.ID, row.Plugin))
			}
		}
		if len(lines) == 0 {
			return "No harness services are active.", nil
		}
		return "Active harness services\n" + strings.Join(lines, "\n"), nil
	}
	return unloadPluginService(runtime, rows, args[1])
}

func unloadPluginService(runtime *services.Runtime, rows []profile.Row, id string) (string, error) {
	cascade, err := serviceCascade(runtime, rows, id, "unload")
	if err != nil {
		return "", err
	}
	if err := runtime.Unload(id); err != nil {
		return "", fmt.Errorf("unload %s: %w", strings.Join(cascade, ", "), err)
	}
	return "Unloaded " + strings.Join(cascade, ", ") + ".", nil
}

func serviceCascade(runtime *services.Runtime, rows []profile.Row, id, action string) ([]string, error) {
	live := make(map[string]profile.Row)
	dependents := make(map[string][]string)
	for _, row := range rows {
		if !runtime.Active(row.ID) {
			continue
		}
		live[row.ID] = row
		for _, dependency := range row.Requires {
			dependents[dependency] = append(dependents[dependency], row.ID)
		}
	}
	if _, ok := live[id]; !ok {
		return nil, fmt.Errorf("harness service %q is inactive or unknown", id)
	}
	// Validate the complete cascade before running any disposers. A native
	// host contract retains its dependencies until the invocation exits.
	cascade := []string{id}
	visited := map[string]bool{id: true}
	for i := 0; i < len(cascade); i++ {
		user := cascade[i]
		if live[user].Kind != "service" {
			return nil, fmt.Errorf("cannot %s %q while host component %q is active. Its services close when Reflect exits", action, id, user)
		}
		for _, next := range dependents[user] {
			if !visited[next] {
				visited[next] = true
				cascade = append(cascade, next)
			}
		}
	}
	return cascade, nil
}
