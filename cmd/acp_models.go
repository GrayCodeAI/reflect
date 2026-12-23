package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/acp"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
)

// acpModels offers ACP clients the models of the configured providers.
type acpModels struct{ settings reflectconfig.Settings }

// Models lists the models that can call tools; Reflect works with no others.
// The user's own providers may leave open whether they can, which counts. A
// provider whose list can't be read is left out.
func (a acpModels) Models(ctx context.Context) ([]acp.Model, error) {
	gw, err := reflectconfig.NewRelayEngineForSettings(a.settings)
	if err != nil {
		return nil, err
	}
	var models []acp.Model
	for _, provider := range gw.Gateways(ctx) {
		if !provider.DeploymentConfigured {
			continue
		}
		list, err := gw.ListModels(ctx, provider.ID, false)
		if err != nil {
			continue
		}
		for _, m := range list {
			undeclared := m.Source == "custom" && len(m.Capabilities) == 0
			if !undeclared && !slices.Contains(m.Capabilities, "tools") {
				continue
			}
			models = append(models, acp.Model{
				Provider: provider.ID, ID: m.ID, CanonicalID: m.CanonicalID,
				Name: m.DisplayName, ProviderName: provider.DisplayName, Description: describeModel(m),
			})
		}
	}
	return models, nil
}

// describeModel tells a model's context window and price in one line.
func describeModel(m reflectconfig.EngineModel) string {
	var parts []string
	if m.ContextWindow > 0 {
		parts = append(parts, formatTokenCountCompact(m.ContextWindow)+" context")
	}
	switch {
	case !m.PriceKnown:
		parts = append(parts, "price unknown")
	case m.InputPricePer1M <= 0 && m.OutputPricePer1M <= 0:
		parts = append(parts, "free")
	default:
		parts = append(parts, fmt.Sprintf("$%g in, $%g out per 1M tokens", m.InputPricePer1M, m.OutputPricePer1M))
	}
	return strings.Join(parts, " · ")
}

// Use switches a session to a model, with what Reflect knows about it.
func (a acpModels) Use(sess *engine.Session, provider, model string) error {
	if !reflectconfig.ProviderConfigured(context.Background(), a.settings, provider) {
		return fmt.Errorf("provider %q is not set up", provider)
	}
	sess.SetProvider(provider)
	sess.SetModel(model)
	sess.SetThinkingEnabled(reflectconfig.ResolveThinkingForModel(a.settings, model, provider))
	applyLiveModelMetadata(sess, provider, model)
	return nil
}
