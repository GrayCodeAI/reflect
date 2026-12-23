package cmd

import (
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

func chatUsing(t *testing.T, settings reflectconfig.Settings, provider, model string) *chatModel {
	t.Helper()
	m := newTestChatModel()
	m.settings = settings
	m.session.SetProvider(provider)
	m.session.SetModel(model)
	return m
}

func answerTo(m *chatModel, command string) displayMsg {
	result, _ := m.handleCommand(command)
	return result.(*chatModel).messages[len(m.messages)-1]
}

// The model that a user names is used with the provider that has it, whatever
// list was open before, and new chats start with it. A provider comes with one
// of its own models: Relay sends a request for a model that the provider
// doesn't have to one that does, so to the former one.
func TestAModelCanBeNamedInAChat(t *testing.T) {
	for _, test := range []struct{ at, with, command, wantProvider, wantModel string }{
		{"openai", "openai/gpt-4o", "/model gpt-4o-mini", "openai", "openai/gpt-4o-mini"},
		{"openai", "openai/gpt-4o", "/model set gpt-4o-mini", "openai", "openai/gpt-4o-mini"},
		{"openai", "openai/gpt-4o", "/model GPT-4O-mini", "openai", "openai/gpt-4o-mini"},
		{"anthropic", "anthropic/claude-sonnet-4-6", "/model openai/gpt-4o", "openai", "openai/gpt-4o"},
		{"openai", "openai/gpt-4o", "/model claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"openai", "openai/gpt-4o", "/config model claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"openai", "openai/gpt-4o", "/config set model claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"openai", "openai/gpt-4o", "/config provider anthropic", "anthropic", "anthropic/"},
		{"openai", "openai/gpt-4o", "/config set provider anthropic", "anthropic", "anthropic/"},
		{"openai", "openai/gpt-4o", "/model own-model", "my_box", "own-model"},
		{"my_box", "own-model", "/model not-listed", "my_box", "not-listed"},
		{"my_box", "own-model", "/model gpt-4o", "openai", "openai/gpt-4o"},
		{"openai", "openai/gpt-4o", "/config provider my-box", "my_box", "own-model"},
	} {
		settings := setUpProviders(t)
		if err := reflectconfig.SaveGlobal(settings); err != nil {
			t.Fatal(err)
		}
		m := chatUsing(t, settings, test.at, test.with)
		m.configModelOptions = []configModelOption{{ID: "from-another-list"}}
		answer := answerTo(m, test.command)
		provider, model := m.session.Provider(), m.session.Model()
		if provider != test.wantProvider || !strings.HasPrefix(model, test.wantModel) {
			t.Errorf("%s with %s: uses %s of %s, want %s of %s (%s)", test.command, test.with, model, provider, test.wantModel, test.wantProvider, answer.content)
		}
		if answer.role == "error" || !strings.Contains(answer.content, model) || !strings.Contains(answer.content, provider) || !strings.Contains(answer.content, "New chats start with it, too.") {
			t.Errorf("%s with %s answers %q", test.command, test.with, answer.content)
		}
		if savedAt, saved := reflectconfig.ActiveProvider(t.Context()), reflectconfig.ActiveModel(t.Context()); savedAt != provider || saved != model {
			t.Errorf("%s with %s: saved %s of %s", test.command, test.with, saved, savedAt)
		}
	}
}

// Only the settings of this run name the server, so the next run couldn't
// start with it.
func TestAProviderOfThisRunIsNotSaved(t *testing.T) {
	m := chatUsing(t, setUpProviders(t), "openai", "openai/gpt-4o")
	answer := answerTo(m, "/model own-model")
	if m.session.Provider() != "my_box" || m.session.Model() != "own-model" || !strings.Contains(answer.content, "Only this run knows my_box") {
		t.Errorf("uses %s of %s, answers %q", m.session.Model(), m.session.Provider(), answer.content)
	}
	if saved := reflectconfig.ActiveModel(t.Context()); saved != "openai/gpt-4o" {
		t.Errorf("saved %s", saved)
	}
}

func TestAChoiceThatCannotBeMadeChangesNothing(t *testing.T) {
	for command, want := range map[string][]string{
		"/model nobody-has-this":        {"nobody-has-this", "Models of openai:"},
		"/config model nobody-has-this": {"nobody-has-this", "Models of openai:"},
		"/config provider gemini":       {"gemini is not set up", "reflect login gemini"},
	} {
		m := chatUsing(t, setUpProviders(t), "openai", "openai/gpt-4o")
		answer := answerTo(m, command)
		for _, part := range want {
			if answer.role != "error" || !strings.Contains(answer.content, part) {
				t.Errorf("%s answers %q, want %q", command, answer.content, part)
			}
		}
		if m.session.Provider() != "openai" || m.session.Model() != "openai/gpt-4o" {
			t.Errorf("%s: uses %s of %s", command, m.session.Model(), m.session.Provider())
		}
	}
}

// Commands that take their arguments from a shared parser got them without
// their name, so the first one was lost.
func TestCommandsGetAllTheirArguments(t *testing.T) {
	settings := setUpProviders(t)
	m := chatUsing(t, settings, "openai", "openai/gpt-4o")
	if answer := answerTo(m, "/config set theme dark"); answer.role == "error" || reflectconfig.LoadGlobalSettings().Theme != "dark" {
		t.Errorf("/config set theme dark: %q, theme %q", answer.content, reflectconfig.LoadGlobalSettings().Theme)
	}
	if answer := answerTo(m, "/config get theme"); answer.content != "theme = dark" {
		t.Errorf("/config get theme: %q", answer.content)
	}
	answerTo(m, "/refactor internal/tool")
	messages := m.session.RawMessages()
	if len(messages) == 0 || !strings.Contains(messages[len(messages)-1].Content, "## Scope\ninternal/tool\n") {
		t.Errorf("/refactor internal/tool asks for: %v", messages)
	}
}
