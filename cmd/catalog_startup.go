package cmd

import (
	"context"
	"os"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

var (
	refreshCatalogFlag     bool
	skipCatalogRefreshFlag bool
)

func ensureCatalogBeforeAgent(ctx context.Context, strict bool) error {
	if !usingRelayModel() {
		return nil
	}
	opts := reflectconfig.CatalogStartupOptions{
		ForceRefresh:    refreshCatalogFlag,
		SkipAutoRefresh: skipCatalogRefreshFlag,
		VerboseOutput:   refreshCatalogFlag,
	}
	// The catalog doesn't list a custom provider's models, so not reaching it
	// must not stop a session that uses one.
	if strict && !usingCustomProvider() {
		return reflectconfig.PrepareCatalogForSession(ctx, os.Stderr, opts)
	}
	reflectconfig.StartupCatalogPrefetch(ctx)
	return nil
}

// usingCustomProvider reports whether the effective provider is one of the
// user's custom_providers.
func usingCustomProvider() bool {
	settings, err := loadEffectiveSettings()
	if err != nil {
		return false
	}
	_, provider := effectiveModelAndProvider(settings, "")
	return isCustomProvider(settings, provider)
}

func startBackgroundCatalogRefresh(ctx context.Context) {
	if skipCatalogRefreshFlag || !usingRelayModel() {
		return
	}
	reflectconfig.ScheduleBackgroundCatalogRefresh(ctx)
}
