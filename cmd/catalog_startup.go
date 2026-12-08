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
	if strict {
		return reflectconfig.PrepareCatalogForSession(ctx, os.Stderr, opts)
	}
	reflectconfig.StartupCatalogPrefetch(ctx)
	return nil
}

func startBackgroundCatalogRefresh(ctx context.Context) {
	if skipCatalogRefreshFlag || !usingRelayModel() {
		return
	}
	reflectconfig.ScheduleBackgroundCatalogRefresh(ctx)
}
