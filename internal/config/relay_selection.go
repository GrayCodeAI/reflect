package config

import (
	"context"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

type (
	Selection        = gateway.Selection
	SelectionOptions = gateway.SelectionOptions
)

// EffectiveSelection resolves persisted selection and optional host overrides
// through Relay's host-neutral engine contract.
func EffectiveSelection(ctx context.Context, opts SelectionOptions) Selection {
	engine, err := newRelayEngine()
	if err != nil {
		return Selection{}
	}
	return engine.EffectiveSelection(ctx, opts)
}

func EffectiveSelectionWithSettings(ctx context.Context, settings Settings, opts SelectionOptions) Selection {
	engine, err := NewRelayEngineForSettings(settings)
	if err != nil {
		return Selection{}
	}
	return engine.EffectiveSelection(ctx, opts)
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

func stripHostModelSelection(s Settings) Settings {
	s.Model = ""
	s.Provider = ""
	return s
}
