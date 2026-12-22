package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/extruntime"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

type extensionsSubcommand struct{}

func init() {
	subcommandRegistry.Register(&extensionsSubcommand{})
}

func (c *extensionsSubcommand) Name() string      { return "extensions" }
func (c *extensionsSubcommand) Aliases() []string { return []string{"ext"} }
func (c *extensionsSubcommand) Description() string {
	return "List and manage in-process extensions"
}

func (c *extensionsSubcommand) Usage() string {
	return "/extensions [list|load|install|remove|run <name> [args...]]"
}

func (c *extensionsSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if len(args) == 0 || args[0] == "list" {
		return m.extensionsList(), nil
	}
	switch args[0] {
	case "load":
		return m.extensionsLoad(), nil
	case "run":
		if len(args) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /extensions run <name> [args...]"})
			return m, nil
		}
		return m.extensionsRun(args[1], args[2:]), nil
	case "install":
		if len(args) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /extensions install <path|git-url|npm-spec>"})
			return m, nil
		}
		return m.extensionsInstall(args[1]), nil
	case "remove":
		if len(args) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /extensions remove <name>"})
			return m, nil
		}
		return m.extensionsRemove(args[1]), nil
	}
	m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /extensions [list|load|install|remove|run <name> [args...]]"})
	return m, nil
}

func (m *chatModel) extensionsList() *chatModel {
	r := extruntime.New()
	cwd, _ := os.Getwd()
	if err := r.LoadAll(cwd); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: " + err.Error()})
		return m
	}
	manifests := r.Manifests()
	if len(manifests) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No extensions loaded. Place a manifest.json under ~/.reflect/extensions/<name>/ or ./.reflect/extensions/<name>/"})
		return m
	}
	var b strings.Builder
	b.WriteString("Extensions:\n")
	for _, man := range manifests {
		b.WriteString(fmt.Sprintf("- %s", man.Name))
		if man.Description != "" {
			b.WriteString(": " + man.Description)
		}
		if len(man.Tools) > 0 {
			b.WriteString(fmt.Sprintf(" [tools: %d]", len(man.Tools)))
		}
		if len(man.Commands) > 0 {
			b.WriteString(fmt.Sprintf(" [commands: %d]", len(man.Commands)))
		}
		b.WriteString("\n")
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimRight(b.String(), "\n")})
	return m
}

func (m *chatModel) extensionsLoad() *chatModel {
	cwd, _ := os.Getwd()
	if err := trust.AllowLoadPath(cwd); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: project is not trusted — run `reflect trust add` first"})
		return m
	}
	r := extruntime.New()
	if err := r.LoadAll(cwd); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: " + err.Error()})
		return m
	}
	// Register extension tools into the session's registry so the model
	// can call them next turn, and wire hook interceptors into the
	// tool pipeline.
	if m.session != nil {
		reg := m.session.Tools().Registry()
		if err := r.RegisterTools(reg); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: " + err.Error()})
			return m
		}
		_ = r.RegisterInterceptors(m.session.Tools().Pipeline())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.Notify(ctx, "session_start")
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Loaded %d extension(s)", len(r.Manifests()))})
	return m
}

func (m *chatModel) extensionsInstall(spec string) *chatModel {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// Packages are installed via internal/packages; import the surface
	// through a thin local call to avoid a cmd→packages cycle in tests.
	pkg, err := installPackage(ctx, spec)
	if err != nil {
		what := "install: "
		if pkg.Name != "" {
			what = "Installed " + pkg.Name + ", but not all of it: "
		}
		m.messages = append(m.messages, displayMsg{role: "error", content: what + err.Error()})
		return m
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Installed %s %s — run /extensions load to activate", pkg.Name, pkg.Version)})
	return m
}

func (m *chatModel) extensionsRemove(name string) *chatModel {
	if err := removePackage(name); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "remove: " + err.Error()})
		return m
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Removed %s (restart or /extensions load to refresh)", name)})
	return m
}

func (m *chatModel) extensionsRun(name string, args []string) *chatModel {
	cwd, _ := os.Getwd()
	if err := trust.AllowLoadPath(cwd); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: project is not trusted — run `reflect trust add` first"})
		return m
	}
	r := extruntime.New()
	if err := r.LoadAll(cwd); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions: " + err.Error()})
		return m
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := r.ExecuteCommand(ctx, name, args)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "extensions run: " + err.Error()})
		return m
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimRight(out, "\n")})
	return m
}
