package config

import (
	"context"
	"strings"

	"github.com/GrayCodeAI/relay-go/catalog"
	relayconfig "github.com/GrayCodeAI/relay-go/config"
)

// CompiledCatalogV1 is retained only for lower-level migration/security tests.
// Production Reflect code consumes engine DTOs exclusively.
func CompiledCatalogV1() *catalog.CompiledCatalog {
	compiled, err := catalog.LoadCatalog(context.Background(), catalog.LoadCatalogOptions{CachePath: catalog.DefaultCachePath()})
	if err == nil && compiled != nil {
		return compiled
	}
	bootstrap := catalog.BootstrapCatalog()
	compiled, _ = catalog.CompileCatalog(&bootstrap)
	return compiled
}

func deploymentHasSecrets(deployment relayconfig.DeploymentConfig) bool {
	return strings.TrimSpace(deployment.APIKey) != "" || strings.TrimSpace(deployment.Token) != "" ||
		strings.TrimSpace(deployment.SecretAccessKey) != "" || strings.TrimSpace(deployment.AccessKeyID) != "" ||
		strings.TrimSpace(deployment.SessionToken) != ""
}
