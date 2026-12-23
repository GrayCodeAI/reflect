package config

import (
	"context"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/theme"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

// PersistAPIKey saves a provider API key via relay (OS secret store).
func PersistAPIKey(ctx context.Context, envKey, secret string) error {
	envKey = strings.TrimSpace(envKey)
	if strings.TrimSpace(secret) == "" || envKey == "" {
		return nil
	}
	normalized, reason, ok := gateway.NormalizeAPIKey(secret)
	if !ok {
		return fmt.Errorf("invalid API key: %s", reason)
	}
	engine, err := newRelayEngine()
	if err != nil {
		return err
	}
	if err := engine.SaveCredentialEnv(ctx, envKey, normalized); err != nil {
		return err
	}
	InvalidateConfigUICache()
	return nil
}

// CredentialInference is one relay provider match for a pasted API key.
type CredentialInference struct {
	ProviderID   string
	DeploymentID string
	EnvVar       string
	DisplayName  string
}

// CredentialProviderOption is one relay provider row for /config pickers.
type CredentialProviderOption struct {
	ProviderID   string
	DeploymentID string
	EnvVar       string
	DisplayName  string
	Inferred     bool
	RequiresKey  bool
	Rank         int
}

// CredentialResolveResult is relay paste-key resolution (format check + full provider list; no prefix inference).
type CredentialResolveResult struct {
	FormatOK                bool
	FormatError             string
	Providers               []CredentialProviderOption
	ProbeDisambiguationUsed bool
}

// SaveCredential validates, probes, and stores via relay keychain.
func SaveCredential(ctx context.Context, inference CredentialInference, secret string) error {
	normalized, reason, ok := gateway.NormalizeAPIKey(secret)
	if !ok {
		return fmt.Errorf("invalid API key: %s", reason)
	}
	engine, err := newRelayEngine()
	if err != nil {
		return err
	}
	if _, err := engine.SaveCredential(ctx, inference.ProviderID, normalized); err != nil {
		return err
	}
	InvalidateConfigUICache()
	return nil
}

// HasStoredCredentialForProvider reports whether the OS secret store has a key for this gateway.
func HasStoredCredentialForProvider(ctx context.Context, providerID string) bool {
	engine, err := newRelayEngine()
	if err != nil {
		return false
	}
	status, err := engine.CredentialStatus(ctx, providerID)
	return err == nil && status.Configured
}

// CredentialEnvironmentConflict reports a safe environment-vs-keychain
// mismatch for a provider. It returns identifiers only, never secret values.
func CredentialEnvironmentConflict(ctx context.Context, providerID string) (envVar string, conflict bool) {
	engine, err := newRelayEngine()
	if err != nil {
		return "", false
	}
	status, err := engine.CredentialStatus(ctx, providerID)
	if err != nil {
		return "", false
	}
	envVar = status.EnvironmentVariable
	if envVar == "" {
		envVar = status.EnvVar
	}
	return envVar, status.EnvironmentConflict
}

// ConfiguredCredentialProviders returns setup gateways with a stored API key.
func ConfiguredCredentialProviders() []string {
	return configuredCredentialProvidersCached(context.Background())
}

// FormatCredentialCLIStatus returns reflect credentials status output (providers, not raw env names).
func FormatCredentialCLIStatus(ctx context.Context) string {
	if ctx == nil {
		ctx = context.Background()
	}
	report := CredentialStorageStatus(ctx)
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s only\n", theme.Tint("Credential storage:", theme.ReportMuted), theme.Tint(report.PlatformStore, theme.ReportInfo))
	if report.Writable {
		b.WriteString("  " + theme.Tint("Keychain:", theme.ReportMuted) + " " + theme.Tint("writable", theme.ReportSuccess) + "\n")
	} else {
		fmt.Fprintf(&b, "  %s %s\n", theme.Tint("Keychain:", theme.ReportMuted), theme.Tint(report.Detail, theme.ReportWarn))
	}
	providers := ConfiguredCredentialProviders()
	if len(providers) == 0 {
		b.WriteString("  " + theme.Tint("Configured:", theme.ReportMuted) + " " + theme.Tint("(none)", theme.ReportWarn) + "\n")
	} else {
		fmt.Fprintf(&b, "  %s %s\n", theme.Tint("Configured:", theme.ReportMuted), theme.Tint(strings.Join(providers, ", "), theme.ReportInfo))
	}
	if engine, err := newRelayEngine(); err == nil {
		if hint := gateway.UnusedKeysHint(gateway.UnusedEnvironmentKeys(ctx, engine)); hint != "" {
			b.WriteString("  " + theme.Tint(hint, theme.ReportMuted) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// UseEnvironmentKeys is gateway.UseEnvironmentKeys.
func UseEnvironmentKeys() { gateway.UseEnvironmentKeys() }

// EnvKeysVar is gateway.EnvKeysVar.
const EnvKeysVar = gateway.EnvKeysVar

// RemoveStoredCredential deletes stored API key(s) for a provider name or env var.
func RemoveStoredCredential(ctx context.Context, target string) ([]string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, fmt.Errorf("provider or env var name required")
	}
	engine, err := newRelayEngine()
	if err != nil {
		return nil, err
	}
	provider, ok := engineCredentialProvider(engine.CredentialProviders(ctx), target)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", target)
	}
	status, err := engine.CredentialStatus(ctx, provider.ProviderID)
	if err != nil || !status.Configured {
		return nil, fmt.Errorf("no stored credential for %q", target)
	}
	if err := engine.RemoveCredential(ctx, provider.ProviderID); err != nil {
		return nil, err
	}
	InvalidateConfigUICache()
	return []string{provider.EnvVar}, nil
}

// MaskCredentialForProvider returns a partially masked API key for UI display.
func MaskCredentialForProvider(ctx context.Context, provider string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	engine, err := newRelayEngine()
	if err == nil {
		status, statusErr := engine.CredentialStatus(ctx, provider)
		if statusErr == nil && status.Masked != "" {
			return status.Masked
		}
	}
	return "••••••••"
}

func maskCredentialSecret(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return "••••••••"
	}
	if len(secret) <= 8 {
		return strings.Repeat("•", len(secret))
	}
	// Show only the last 4 characters; a fixed bullet count hides both the
	// provider-identifying prefix and the secret's true length.
	return strings.Repeat("•", 8) + toolsafety.TruncateTailToUTF8Boundary(secret, 4)
}

// HostEnvironmentSummary formats non-secret OS, arch, and CPU facts from Relay.
func HostEnvironmentSummary(ctx context.Context) string {
	env := gateway.CollectHostEnvironment(ctx)
	if env.OSName == "" && env.AppArch == "" {
		return ""
	}
	label := strings.TrimSpace(env.OSName + " " + env.OSVersion)
	if env.AppArch != "" && env.CPULogicalCnt > 0 {
		return fmt.Sprintf("%s (%s, %d CPUs)", label, env.AppArch, env.CPULogicalCnt)
	}
	if env.AppArch != "" {
		return fmt.Sprintf("%s (%s)", label, env.AppArch)
	}
	return label
}

// CredentialInferenceForProvider returns save metadata for a gateway chosen in /config.
func CredentialInferenceForProvider(providerID string) (CredentialInference, error) {
	engine, err := newRelayEngine()
	if err != nil {
		return CredentialInference{}, err
	}
	inf, ok := engineCredentialProvider(engine.CredentialProviders(context.Background()), providerID)
	if !ok {
		return CredentialInference{}, fmt.Errorf("unknown provider %q", providerID)
	}
	return CredentialInference{
		ProviderID:   inf.ProviderID,
		DeploymentID: inf.DeploymentID,
		EnvVar:       inf.EnvVar,
		DisplayName:  inf.DisplayName,
	}, nil
}

// LocalCredentialInference returns setup metadata for no-key providers (e.g. Ollama).
func LocalCredentialInference(providerID string) (CredentialInference, error) {
	return CredentialInferenceForProvider(providerID)
}

// FormatConfigProviderError maps relay setup errors to user-facing /config hints.
func FormatConfigProviderError(providerID string, err error) string {
	if err == nil {
		return ""
	}
	return gateway.FormatSetupError(providerID, err)
}

func engineCredentialProvider(providers []gateway.CredentialProvider, target string) (gateway.CredentialProvider, bool) {
	target = strings.TrimSpace(target)
	for _, provider := range providers {
		if strings.EqualFold(provider.ProviderID, target) || strings.EqualFold(provider.EnvVar, target) {
			return provider, true
		}
	}
	return gateway.CredentialProvider{}, false
}
