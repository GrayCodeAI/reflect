package cmd

import (
	"context"
	"fmt"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

// chooseModel switches this chat to the model that the user calls name, with
// the provider that has it. scope tells which chats the choice is for.
func (m *chatModel) chooseModel(name string) (scope string, err error) {
	provider, model, err := m.modelCalled(name)
	if err != nil {
		return "", err
	}
	return m.choose(provider, model)
}

// chooseProvider goes on with another provider and the model it has for the
// one in use, or else its default model.
func (m *chatModel) chooseProvider(provider string) (scope string, err error) {
	ctx := context.Background()
	if !reflectconfig.ProviderConfigured(ctx, m.settings, provider) {
		return "", fmt.Errorf("%s is not set up. Save its key with /config, or in a shell with: reflect login %s", provider, provider)
	}
	gateway, err := reflectconfig.NewRelayEngineForSettings(m.settings)
	if err != nil {
		return "", err
	}
	if _, model, ok := gateway.FindModel(ctx, provider, m.session.Model()); ok {
		return m.choose(provider, model)
	}
	selection := reflectconfig.EffectiveSelectionWithSettings(ctx, m.settings, reflectconfig.SelectionOptions{ProviderOverride: provider})
	if strings.TrimSpace(selection.Model) == "" {
		return "", fmt.Errorf("%s has no default model. Choose one of its models with /model", provider)
	}
	return m.choose(provider, selection.Model)
}

// modelCalled returns the provider that has the model called name and the
// provider's id for it. The chat's provider comes first.
func (m *chatModel) modelCalled(name string) (provider, model string, err error) {
	gateway, err := reflectconfig.NewRelayEngineForSettings(m.settings)
	if err != nil {
		return "", "", err
	}
	current := m.session.Provider()
	for _, provider := range []string{current, ""} {
		if at, id, ok := gateway.FindModel(context.Background(), provider, name); ok {
			return at, id, nil
		}
	}
	if isCustomProvider(m.settings, current) {
		return current, name, nil // the user's own server may have more than its settings name
	}
	const most = 10
	known := configModelChoices(loadConfigModelOptions(current), false)
	hint := "No provider that is set up has a model called " + name + "."
	if len(known) > 0 {
		hint += "\nModels of " + current + ":\n  " + strings.Join(known[:min(most, len(known))], "\n  ")
	}
	if len(known) > most {
		hint += fmt.Sprintf("\n  … and %d more", len(known)-most)
	}
	return "", "", fmt.Errorf("%s\nBrowse all of them with /model", hint)
}

// choose switches this chat to a provider's model and saves the choice, unless
// only the settings of this run name the provider: the next run wouldn't know it.
func (m *chatModel) choose(provider, model string) (scope string, err error) {
	save := !isCustomProvider(m.settings, provider) || isCustomProvider(reflectconfig.LoadGlobalSettings(), provider)
	if save {
		if err := reflectconfig.SetActiveSelection(context.Background(), provider, model); err != nil {
			return "", err
		}
		scope = "New chats start with it, too."
	} else {
		scope = "Only this run knows " + provider + ", from --settings, so new chats don't start with it."
	}
	m.session.SetProvider(provider)
	m.session.SetModel(model)
	if save {
		m.adoptSavedSelection() // with Relay's name for the model
	} else {
		m.applySessionModelMetadata()
	}
	m.session.SetThinkingEnabled(reflectconfig.ResolveThinkingForModel(reflectconfig.LoadSettings(), m.session.Model(), provider))
	next, _ := m.rebuildSessionTransport()
	next.invalidateConnStatus()
	*m = next
	return scope, nil
}
