package config

import (
	"context"
	"os"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

type (
	Selection        = gateway.Selection
	SelectionOptions = gateway.SelectionOptions
)

// EffectiveSelection resolves persisted selection and optional host overrides
// through Relay's host-neutral engine contract.
func EffectiveSelection(ctx context.Context, opts SelectionOptions) Selection {
	return effectiveSelection(ctx, globalCustomProviders(), opts)
}

func EffectiveSelectionWithSettings(ctx context.Context, settings Settings, opts SelectionOptions) Selection {
	return effectiveSelection(ctx, gatewayCustomGateways(settings.CustomProviders), opts)
}

func effectiveSelection(ctx context.Context, custom []gateway.CustomProviderConfig, opts SelectionOptions) Selection {
	if gateway.NamesOllama(opts.ProviderOverride, opts.ModelOverride) {
		gateway.UseOllama()
	}
	engine, err := gateway.New(ctx, custom)
	if err != nil {
		return Selection{}
	}
	if provider, model, ok := engine.FindModel(ctx, opts.ProviderOverride, opts.ModelOverride); ok {
		opts.ProviderOverride, opts.ModelOverride = provider, model
	}
	selection := engine.EffectiveSelection(ctx, opts)
	if selection.Model == "" && engine.LearnOllamaModels(ctx, selection.Provider) {
		selection = engine.EffectiveSelection(ctx, opts)
	}
	return selection
}

// UseOllama lets this process use Ollama without setting it up first if the
// environment has its address or it is the chosen provider.
func UseOllama(ctx context.Context) {
	if os.Getenv(gateway.OllamaAddressVar) != "" || gateway.NamesOllama(ActiveProvider(ctx), "") {
		gateway.UseOllama()
	}
}

// CheckOllama says why Ollama can't answer with the model, or returns nil.
func CheckOllama(ctx context.Context, settings Settings, model string) error {
	engine, err := NewRelayEngineForSettings(settings)
	if err != nil {
		return err
	}
	return engine.CheckOllama(ctx, model)
}

// ProviderConfigured reports whether provider has the key or address it needs.
func ProviderConfigured(ctx context.Context, settings Settings, provider string) bool {
	engine, err := NewRelayEngineForSettings(settings)
	if err != nil {
		return false
	}
	provider = gateway.NormalizeProviderID(provider)
	for _, candidate := range engine.Gateways(ctx) {
		if gateway.NormalizeProviderID(candidate.ID) == provider {
			return candidate.DeploymentConfigured
		}
	}
	return false
}

// ActiveModel returns the selected model from relay provider.json (not reflect settings).
func ActiveModel(ctx context.Context) string {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err != nil {
		return ""
	}
	return engine.ActiveSelection(ctx).Model
}

// ActiveProvider returns the selected provider from relay provider.json.
func ActiveProvider(ctx context.Context) string {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err != nil {
		return ""
	}
	return engine.ActiveSelection(ctx).Provider
}

// ActiveProviderID canonicalizes a host-facing provider/gateway id through Relay runtime.
func ActiveProviderID(provider string) string {
	return gateway.NormalizeProviderID(provider)
}

// SetActiveModel persists model selection to relay provider.json.
func SetActiveModel(ctx context.Context, modelID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err != nil {
		return err
	}
	return engine.SetActiveModel(ctx, modelID)
}

// SetActiveProvider persists provider selection to relay provider.json.
func SetActiveProvider(ctx context.Context, provider string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err != nil {
		return err
	}
	return engine.SetActiveProvider(ctx, provider)
}

// SetActiveSelection persists the choice of a provider together with its model.
func SetActiveSelection(ctx context.Context, provider, modelID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err != nil {
		return err
	}
	return engine.SetSelection(ctx, provider, modelID)
}

func stripHostModelSelection(s Settings) Settings {
	s.Model = ""
	s.Provider = ""
	return s
}
