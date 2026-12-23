package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/resilience/health"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

func doctorReport(settings reflectconfig.Settings) string {
	// Diagnostics must report the requested/effective selection even when its
	// credential is missing; readiness and health sections explain why it is
	// not yet usable. Hiding it as auto/default makes misconfiguration harder
	// to diagnose.
	selection := resolveSelection(settings)
	modelName, providerName := selection.Model, selection.Provider
	if providerName == "" {
		providerName = "auto"
	}
	if modelName == "" {
		modelName = "default"
	}

	cwd, _ := os.Getwd()
	var b strings.Builder
	b.WriteString("Reflect doctor\n")
	b.WriteString(fmt.Sprintf("Version: %s\n", version))
	b.WriteString(fmt.Sprintf("Go version: %s\n", runtime.Version()))
	if host := reflectconfig.HostEnvironmentSummary(context.Background()); host != "" {
		b.WriteString(fmt.Sprintf("Host: %s\n", host))
	}
	b.WriteString(fmt.Sprintf("Directory: %s\n", cwd))
	b.WriteString(fmt.Sprintf("Provider: %s\n", providerName))
	b.WriteString(fmt.Sprintf("Model: %s\n", modelName))

	// Binary size
	if exe, err := os.Executable(); err == nil {
		if info, err := os.Stat(exe); err == nil {
			b.WriteString(fmt.Sprintf("Binary size: %.1f MB\n", float64(info.Size())/(1024*1024)))
		}
	}

	// Ecosystem versions
	b.WriteString("\nEcosystem versions:\n")
	for _, component := range []struct{ directory, product string }{
		{directory: "relay", product: "Relay"},
	} {
		versionFile := filepath.Join(filepath.Dir(cwd), component.directory, "VERSION")
		// #nosec G304 -- versionFile is built from a fixed sibling-repo list
		if data, err := os.ReadFile(versionFile); err == nil {
			b.WriteString(fmt.Sprintf("  %s (%s): %s\n", component.product, component.directory, strings.TrimSpace(string(data))))
		} else {
			b.WriteString(fmt.Sprintf("  %s (%s): not checked out\n", component.product, component.directory))
		}
	}
	b.WriteString("\n" + reflectconfig.FormatEcosystemPanel(context.Background(), providerName, modelName) + "\n")
	b.WriteString("\n" + reflectconfig.FormatCatalogHealth(reflectconfig.CatalogHealthReport(context.Background())) + "\n")
	preflight := reflectconfig.EnginePreflightReportWithSettings(context.Background(), settings, reflectconfig.EnginePreflightOptions{})
	b.WriteString("\n" + reflectconfig.FormatEnginePreflight(preflight) + "\n")
	b.WriteString("\n" + formatBackendStatuses() + "\n")
	b.WriteString("\n" + reflectconfig.CredentialStorageStatus(context.Background()).Formatted + "\n")
	if deployReport, err := reflectconfig.DeploymentStatusReportWithSettings(context.Background(), settings, modelName); err == nil {
		b.WriteString("\n" + deployReport + "\n")
	}
	if gw, gwErr := gateway.New(context.Background(), nil); gwErr == nil && gw != nil {
		cacheSnap := gw.CacheTelemetry()
		routes := gw.RouteTelemetry()
		b.WriteString(fmt.Sprintf("Adaptive routing: enabled=%v (%d observed route(s)) | Prompt cache hit rate: %.1f%%\n",
			strings.EqualFold(strings.TrimSpace(os.Getenv("REFLECT_ADAPTIVE_ROUTING")), "1") || strings.EqualFold(strings.TrimSpace(os.Getenv("REFLECT_ADAPTIVE_ROUTING")), "true"),
			len(routes),
			cacheSnap.TokenHitRate*100))
	}
	b.WriteString("\n" + envSummaryWithSelection(providerName, modelName, false) + "\n")
	b.WriteString("\nGit:\n")
	if branch := branchSummary(); branch != "" {
		for _, line := range strings.Split(branch, "\n") {
			b.WriteString("  " + line + "\n")
		}
	}

	// Project instructions
	if md := reflectconfig.LoadAgentsMD(); md != "" {
		b.WriteString("\nProject instructions: found\n")
	} else {
		b.WriteString("\nProject instructions: not found (consider creating AGENTS.md)\n")
	}

	// Installed skills (reflect ships none; skills come from user/marketplace installs)
	skillsDir := filepath.Join(storage.StateDir(), "skills")
	if entries, err := os.ReadDir(skillsDir); err == nil && len(entries) > 0 {
		b.WriteString(fmt.Sprintf("Installed skills: %d\n", len(entries)))
	} else {
		b.WriteString("Installed skills: none (install with `reflect skills install`)\n")
	}
	// Warn when installed skills drifted from the lockfile pins (content
	// changed or SKILL.md removed after install). Warn-only: local edits are
	// legitimate, they just mean the install is no longer reproducible.
	if drift := plugin.VerifyInstalledSkills("user"); len(drift) > 0 {
		b.WriteString("Skills lock drift:\n")
		const maxDriftLines = 5
		for i, line := range drift {
			if i >= maxDriftLines {
				b.WriteString(fmt.Sprintf("  - ... and %d more (reinstall to re-pin)\n", len(drift)-maxDriftLines))
				break
			}
			b.WriteString("  - " + line + "\n")
		}
	}

	b.WriteString(fmt.Sprintf("Configured MCP servers: %d\n", len(configuredStartupMCPServers(settings))))
	b.WriteString(fmt.Sprintf("Built-in tools: %d\n", len(allTools())))

	// Launch environment & outbound proxy diagnostics (DSH util/launch-environment + http-proxy)
	projEnv := filepath.Join(cwd, ".env")
	userEnv := filepath.Join(storage.ConfigDir(), ".env")
	launchEnv := toolsafety.CaptureLaunchEnv(projEnv, userEnv)
	proxyRes := toolsafety.ResolveHTTPProxy(launchEnv)
	b.WriteString(fmt.Sprintf("SSH session: %t\n", launchEnv.IsSSH()))
	if proxyRes.HTTPProxy != "" || proxyRes.HTTPSProxy != "" {
		b.WriteString(fmt.Sprintf("Outbound proxy: http=%q https=%q no_proxy=%q\n", proxyRes.HTTPProxy, proxyRes.HTTPSProxy, proxyRes.NoProxy))
	} else {
		b.WriteString("Outbound proxy: direct (no http_proxy/https_proxy)\n")
	}
	for _, diag := range proxyRes.Diagnostics {
		b.WriteString(fmt.Sprintf("Proxy warning [%s]: %s\n", diag.Origin, diag.Message))
	}
	if lw, ok := sandbox.ResolveLinkedWorktree(cwd); ok {
		b.WriteString(fmt.Sprintf("Linked git worktree common dir: %s (sandbox RW enabled)\n", lw.Common))
	}

	// Session recovery status
	recoveryCandidates := session.ScanForRecovery()
	if len(recoveryCandidates) > 0 {
		b.WriteString(fmt.Sprintf("\nInterrupted sessions: %d (run reflect recover)\n", len(recoveryCandidates)))
	} else {
		b.WriteString("\nInterrupted sessions: none\n")
	}

	b.WriteString("\n" + healthCheckReport(settings, providerName) + "\n")
	return strings.TrimRight(b.String(), "\n")
}

func healthCheckReport(settings reflectconfig.Settings, provider string) string {
	registry := health.NewRegistry()

	registry.Register("api_key", providerCredentialHealthChecker(provider))

	// Settings validation
	registry.Register("config", func(ctx context.Context) health.Check {
		result := reflectconfig.ValidateSettings(settings)
		if result.Valid {
			return health.Check{Name: "config", Status: health.Healthy, Message: "Configuration valid"}
		}
		return health.Check{Name: "config", Status: health.Degraded, Message: result.Error()}
	})

	// Lefthook installation check
	registry.Register("lefthook", func(ctx context.Context) health.Check {
		start := time.Now()
		_, err := exec.LookPath("lefthook")
		if err != nil {
			return health.Check{Name: "lefthook", Status: health.Degraded, Message: "lefthook not installed (git hooks not active)", Duration: time.Since(start)}
		}
		return health.Check{Name: "lefthook", Status: health.Healthy, Message: "lefthook installed", Duration: time.Since(start)}
	})

	// Config syntax check
	registry.Register("config_syntax", func(ctx context.Context) health.Check {
		start := time.Now()
		globalPath := storage.SettingsPath()
		// #nosec G304 -- globalPath is the internal settings path, not external input
		if data, err := os.ReadFile(globalPath); err == nil {
			var raw json.RawMessage
			if err := json.Unmarshal(data, &raw); err != nil {
				return health.Check{Name: "config_syntax", Status: health.Unhealthy, Message: fmt.Sprintf("global settings.json parse error: %v", err), Duration: time.Since(start)}
			}
		}
		return health.Check{Name: "config_syntax", Status: health.Healthy, Message: "config files parse OK", Duration: time.Since(start)}
	})

	results := registry.Run(context.Background())
	var b strings.Builder
	b.WriteString("Health checks:\n")
	for _, check := range results {
		status := auditTint(icons.CheckBold()+" ", doneGreen)
		var msgColor color.Color = textMuted
		if check.Status == health.Unhealthy {
			status = auditTint(icons.CloseThick()+" ", errorCoral)
			msgColor = errorCoral
		} else if check.Status == health.Degraded {
			status = auditTint(icons.Alert()+" ", warnAmber)
			msgColor = warnAmber
		}
		b.WriteString(fmt.Sprintf("  %s %s: %s\n", status, auditTint(check.Name, textPrimary), auditTint(check.Message, msgColor)))
	}
	return strings.TrimRight(b.String(), "\n")
}

func providerCredentialHealthChecker(provider string) health.Checker {
	return func(ctx context.Context) health.Check {
		start := time.Now()
		providerID := diagnosticsProvider(ctx, provider)
		name := "api_key"
		label := "Provider"
		if providerID != "" {
			name = providerID + "_api_key"
			label = providerID
		}

		status := health.Unhealthy
		message := label + " credential not configured"
		if providerID != "" && reflectconfig.HasStoredCredentialForProvider(ctx, providerID) {
			status = health.Healthy
			message = label + " credential configured"
		}
		checkedAt := time.Now()
		return health.Check{
			Name:        name,
			Status:      status,
			Message:     message,
			LastChecked: checkedAt,
			Duration:    checkedAt.Sub(start),
		}
	}
}

func diagnosticsProvider(ctx context.Context, provider string) string {
	provider = strings.TrimSpace(provider)
	if provider == "" || strings.EqualFold(provider, "auto") {
		provider = strings.TrimSpace(reflectconfig.ActiveGateway(ctx))
		if provider == "" || strings.EqualFold(provider, "auto") {
			provider = strings.TrimSpace(reflectconfig.EffectiveSelection(ctx, reflectconfig.SelectionOptions{}).Provider)
		}
	}
	return reflectconfig.ActiveProviderID(provider)
}

func settingsSummary(settings reflectconfig.Settings) string {
	return configCommandSummary(settings) + "\n\n" + auditTint("Settings file: "+storage.SettingsPath(), textMuted)
}

func mcpConfigSummary(settings reflectconfig.Settings) string {
	servers := configuredStartupMCPServers(settings)
	if len(servers) == 0 {
		return auditTint("No MCP servers configured.", textMuted)
	}
	var b strings.Builder
	b.WriteString(auditTint("MCP servers:", textPrimary) + "\n")
	for _, server := range servers {
		command := server.command
		if server.isRemote() {
			command = server.url
		}
		b.WriteString(fmt.Sprintf("  %s: %s %s\n", auditTint(server.name, textPrimary), command, strings.Join(server.args, " ")))
	}
	return strings.TrimRight(b.String(), "\n")
}

func sessionsSummary() string {
	entries, err := session.List()
	if err != nil || len(entries) == 0 {
		return auditTint("No saved sessions.", textMuted)
	}
	var b strings.Builder
	b.WriteString(auditTint("Saved sessions:", textPrimary) + "\n")
	for _, e := range entries {
		cwd := e.CWD
		if cwd == "" {
			cwd = "-"
		}
		model := e.Model
		if model == "" {
			model = "-"
		}
		export := e.ExportPath
		if export == "" {
			export = "-"
		}
		b.WriteString(fmt.Sprintf("  %s  %s  model=%s  cwd=%s\n    export: %s\n    preview: %s\n",
			auditTint(e.ID, textPrimary), e.UpdatedAt.Format("2006-01-02 15:04"), model, cwd, export, e.Preview))
	}
	return strings.TrimRight(b.String(), "\n")
}

func builtInToolsSummary() string {
	plan, err := activeHarnessPlan()
	if err != nil {
		return err.Error()
	}
	eager, lazy := selectedNativeTools(plan)
	return formatBuiltInTools(eager, lazy)
}

func formatBuiltInTools(essential, optional []tool.Tool) string {
	var b strings.Builder
	b.WriteString(auditTint(fmt.Sprintf("Built-in tools (%d total: %d essential, %d optional):", len(essential)+len(optional), len(essential), len(optional)), textPrimary) + "\n")
	b.WriteString("  " + auditTint("Essential (loaded at startup):", textMuted) + "\n")
	for _, t := range essential {
		b.WriteString(fmt.Sprintf("    %s - %s\n", auditTint(t.Name(), textPrimary), t.Description()))
	}
	b.WriteString("  " + auditTint("Optional (lazy-loaded):", textMuted) + "\n")
	for _, t := range optional {
		b.WriteString(fmt.Sprintf("    %s - %s\n", auditTint(t.Name(), textPrimary), t.Description()))
	}
	if summaries := tool.IntentBundleSummary(append(essential, optional...)); len(summaries) > 0 {
		b.WriteString("\n" + auditTint("Intent bundles:", textMuted) + "\n")
		for _, summary := range summaries {
			b.WriteString("  " + summary + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
