package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	"github.com/GrayCodeAI/reflect/internal/engine/scaffold"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	ctxrepomap "github.com/GrayCodeAI/reflect/internal/context/repomap"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/branching"
	"github.com/GrayCodeAI/reflect/internal/engine/lifecycle"
	"github.com/GrayCodeAI/reflect/internal/extruntime"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/prompt"
	"github.com/GrayCodeAI/reflect/internal/prompts"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	reflectmodel "github.com/GrayCodeAI/reflect/internal/provider/routing"
	"github.com/GrayCodeAI/reflect/internal/snapshot"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func buildSystemPrompt() (string, error) {
	return buildSystemPromptWithOptions("", true, true)
}

func buildStartupSystemPrompt() (string, error) {
	return buildSystemPromptWithOptions("", false, false)
}

func buildSystemPromptWithOptions(workspace string, includeWorkspaceContext, includeRepoMap bool) (string, error) {
	plan, err := activeHarnessPlan()
	if err != nil {
		return "", err
	}
	if workspace == "" {
		workspace, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	base, err := buildSelectedSystemPrompt(context.Background(), plan, engine.PromptContext{Workspace: workspace}, func() string {
		return reflectSystemPrompt(workspace, includeWorkspaceContext)
	})
	if err == nil && includeRepoMap && !fixedSystemPrompt(plan) {
		base = injectRepoMap(base, workspace)
	}
	return base, err
}

func explicitSystemPrompt() bool {
	return systemPromptFlag != "" || (harnessRoot != nil && harnessRoot.PersistentFlags().Changed("system-prompt"))
}

func buildSelectedSystemPrompt(ctx context.Context, plan profile.Plan, input engine.PromptContext, fallback func() string) (string, error) {
	if explicitSystemPrompt() && systemPromptFile != "" {
		return "", fmt.Errorf("cannot use both --system-prompt and --system-prompt-file")
	}
	if appendSystemPromptFlag != "" && appendSystemPromptFile != "" {
		return "", fmt.Errorf("cannot use both --append-system-prompt and --append-system-prompt-file")
	}

	// An explicit override replaces the provider before it acquires resources.
	var base string
	if systemPromptFile != "" {
		data, err := os.ReadFile(systemPromptFile)
		if err != nil {
			return "", fmt.Errorf("read --system-prompt-file: %w", err)
		}
		base = string(data)
	} else if explicitSystemPrompt() {
		base = systemPromptFlag
	} else {
		text, err := profilePrompt(ctx, plan, input, fallback)
		if err != nil {
			return "", err
		}
		base = text
	}

	appendPrompt := appendSystemPromptFlag
	if appendSystemPromptFile != "" {
		data, err := os.ReadFile(appendSystemPromptFile)
		if err != nil {
			return "", fmt.Errorf("read --append-system-prompt-file: %w", err)
		}
		appendPrompt = string(data)
	}
	if appendPrompt != "" {
		if base != "" {
			base += "\n\n"
		}
		base += appendPrompt
	}

	return base, nil
}

// reflectSystemPrompt returns Reflect's own prompt for a session in cwd. Without
// the workspace context, the caller adds that later with
// buildDeferredWorkspacePromptContext.
func reflectSystemPrompt(cwd string, includeWorkspaceContext bool) string {
	ctx := prompts.DefaultContext()
	ctx.WorkDir = cwd

	var ws *prompts.WorkspaceContext
	var instructions string
	if includeWorkspaceContext {
		instructions = strings.TrimSpace(reflectconfig.BuildInstructionContext(cwd, addDirs))
		// Gather workspace context and inject into prompt context
		ws = prompts.GatherWorkspaceContext(cwd)
		if ws != nil {
			ctx.GitBranch = ws.GitBranch
			ctx.GitStatus = ws.GitStatus
			if len(ws.RecentCommits) > 0 {
				ctx.RecentCommits = strings.Join(ws.RecentCommits, " / ")
			}
			if len(ws.TopFiles) > 0 {
				ctx.TopFiles = strings.Join(ws.TopFiles, " ")
			}
		}
	}

	// Assemble modular prompt from templates (primary source for tools,
	// practices, communication). prompt.System() provides only the identity
	// preamble and system-level instructions the templates don't cover.
	modularPrompt, err := prompts.BuildSystemPrompt(ctx)
	if err != nil {
		// Fall back to preamble-only if templates fail
		modularPrompt = ""
	}

	base := prompt.System() + "\n\n" + reflectconfig.BuildWorkspaceStartupContext(cwd, addDirs)
	if modularPrompt != "" {
		base += "\n\n" + modularPrompt
	}
	if instructions != "" {
		base += "\n\n" + instructions
	}
	if ws != nil {
		wsFormatted := ws.Format()
		if wsFormatted != "" {
			base += "\n\n" + wsFormatted
		}
	}

	return base
}

func buildDeferredWorkspacePromptContext() string {
	if p := mountedHarness.Load(); p != nil && fixedSystemPrompt(*p) {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	var sections []string
	if deferred := strings.TrimSpace(reflectconfig.BuildDeferredContextWithDirs(addDirs)); deferred != "" {
		sections = append(sections, deferred)
	}
	if ws := prompts.GatherWorkspaceContext(cwd); ws != nil {
		if formatted := strings.TrimSpace(ws.Format()); formatted != "" {
			sections = append(sections, formatted)
		}
	}
	// Repo map remains opt-in and is appended after first paint for chat startup.
	base := injectRepoMap("", cwd)
	if trimmed := strings.TrimSpace(base); trimmed != "" {
		sections = append(sections, trimmed)
	}
	return strings.Join(sections, "\n\n")
}

const startupPlaceholderProvider = "anthropic"

// injectRepoMap generates a repo map of the current directory and appends
// it to the system prompt when the repo_map setting is enabled.
//
// Both opt-ins (--repo-map flag and the repo_map setting) go through the
// canonical internal/context/repomap path: graph-ranked (PageRank + churn)
// symbols under a token budget. See
// docs/plans/top20-p1-repomap-context.md.
func injectRepoMap(base, cwd string) string {
	if cwd == "" {
		return base
	}
	// --repo-map opts into the AST-ranked, PageRank-weighted overview (Aider
	// parity) at the --map-tokens budget, independent of the settings toggle.
	if repoMapFlag {
		budget := mapTokensFlag
		if budget <= 0 {
			budget = ctxrepomap.DefaultBudget
		}
		return appendCanonicalRepoMap(base, cwd, budget)
	}

	settings := reflectconfig.LoadSettings()
	if settings.RepoMap == nil || !*settings.RepoMap {
		return base
	}
	maxTokens := settings.RepoMapMaxTokens
	if maxTokens <= 0 {
		maxTokens = 2000
	}
	return appendCanonicalRepoMap(base, cwd, maxTokens)
}

func appendCanonicalRepoMap(base, cwd string, budget int) string {
	formatted, err := ctxrepomap.RepoMap(cwd, budget)
	if err != nil || formatted == "" {
		return base
	}
	return base + "\n\n# Repository Map\n" + formatted
}

func loadEffectiveSettings() (reflectconfig.Settings, error) {
	return reflectconfig.LoadSettingsWithOverride(settingsFlag)
}

func resolveSelection(settings reflectconfig.Settings) reflectconfig.Selection {
	return selectModel(settings, "")
}

// selectModel is what a run uses: the model called wanted, or what the user has
// chosen if that is empty.
func selectModel(settings reflectconfig.Settings, wanted string) reflectconfig.Selection {
	return reflectconfig.EffectiveSelectionWithSettings(context.Background(), settings, reflectconfig.SelectionOptions{
		ProviderOverride: firstNonEmptyTrimmed(provider, settings.Provider),
		ModelOverride:    firstNonEmptyTrimmed(wanted, model, settings.Model),
	})
}

// checkPrivateProvider refuses to start with a private provider (Ollama or one
// of custom_providers) that isn't configured while another provider is. Relay up
// to 1.2.0 then hands the prompt to that other one, which could be a cloud
// service; later versions fail at the first request instead.
func checkPrivateProvider(settings reflectconfig.Settings, selection reflectconfig.Selection) error {
	ctx := context.Background()
	if gateway.NormalizeProviderID(selection.Provider) == configProviderOllama {
		return reflectconfig.CheckOllama(ctx, settings, selection.Model)
	}
	if firstNonEmptyTrimmed(provider, settings.Provider) != "" {
		return nil // an explicit choice is never replaced
	}
	if selection.Provider != resolveSelection(settings).Provider {
		return nil // nor is that of a model by its name
	}
	stored := reflectconfig.ActiveProvider(ctx)
	chosen := gateway.NormalizeProviderID(stored)
	if chosen == "" || (chosen != configProviderOllama && !isCustomProvider(settings, chosen)) {
		return nil
	}
	if chosen == gateway.NormalizeProviderID(selection.Provider) &&
		(!selection.HasConfiguredDeployment || reflectconfig.ProviderConfigured(ctx, settings, chosen)) {
		return nil
	}
	return fmt.Errorf("the selected provider %q can't be used, and Reflect won't send your prompt to another one instead: check its key and address with /config or reflect preflight, or choose another one with: reflect config provider NAME", stored)
}

// isCustomProvider reports whether id is one of the user's custom_providers.
func isCustomProvider(settings reflectconfig.Settings, id string) bool {
	id = gateway.NormalizeProviderID(id)
	return id != "" && slices.ContainsFunc(settings.CustomProviders, func(p reflectconfig.CustomProviderConfig) bool {
		return gateway.NormalizeProviderID(p.Name) == id
	})
}

// startupSelection is what the user has chosen, so that the chat can open with
// it. Both fields are empty if nothing is chosen yet.
func startupSelection(settings reflectconfig.Settings) reflectconfig.Selection {
	if p := mountedHarness.Load(); p != nil && p.Choice("model") != "model.relay" {
		_, provider, model, _ := customHarnessBackend(*p)
		return reflectconfig.Selection{Model: model, Provider: provider}
	}
	if firstNonEmptyTrimmed(provider, model, settings.Provider, settings.Model) != "" {
		// A saved model must not end up with the provider of the command line.
		return resolveSelection(settings)
	}

	explicitProvider, explicitModel := explicitSelection(context.Background())
	providerID := reflectconfig.ActiveProviderID(explicitProvider)
	modelID := strings.TrimSpace(explicitModel)
	if providerID == "" && modelID == "" && len(settings.CustomProviders) > 0 {
		// The settings of a custom provider say which model to use when none
		// is chosen.
		if selection := resolveSelection(settings); selection.HasConfiguredDeployment && isCustomProvider(settings, selection.Provider) {
			return selection
		}
	}

	if providerID == "" && modelID != "" {
		providerID = reflectconfig.ActiveProviderID(reflectconfig.ProviderOfModelWithSettings(settings, modelID))
	}
	if modelID == "" && providerID != "" {
		modelID = strings.TrimSpace(reflectconfig.DefaultModelForProviderWithSettings(settings, providerID))
	}

	return reflectconfig.Selection{
		Provider: providerID,
		Model:    modelID,
	}
}

// effectiveModelAndProvider is selectModel, or the client of a custom harness.
func effectiveModelAndProvider(settings reflectconfig.Settings, wanted string) (string, string) {
	if p := mountedHarness.Load(); p != nil && p.Choice("model") != "model.relay" {
		_, provider, model, _ := customHarnessBackend(*p)
		return model, provider
	}
	selection := selectModel(settings, wanted)
	if !selection.HasConfiguredDeployment {
		return "", ""
	}
	return selection.Model, selection.Provider
}

func newStartupReflectSession(selection reflectconfig.Selection, systemPrompt string, registry *tool.Registry) *engine.Session {
	if p := mountedHarness.Load(); p != nil && p.Choice("model") != "model.relay" {
		client, provider, model, err := customHarnessBackend(*p)
		if err != nil {
			client = engine.NewUnavailableChatClient(err)
		}
		return engine.NewSessionWithClient(client, provider, model, systemPrompt, registry, false)
	}
	providerID := strings.TrimSpace(selection.Provider)
	if providerID == "" {
		providerID = startupPlaceholderProvider
	}
	return engine.NewSession(providerID, strings.TrimSpace(selection.Model), systemPrompt, registry)
}

// chosenFor is the selection of a run whose provider and model are known.
func chosenFor(settings reflectconfig.Settings, provider, model string) reflectconfig.Selection {
	selection := selectModel(settings, model)
	selection.Provider = firstNonEmptyTrimmed(provider, selection.Provider)
	selection.Model = firstNonEmptyTrimmed(model, selection.Model)
	return selection
}

func newReflectSession(settings reflectconfig.Settings, effectiveProvider, effectiveModel, systemPrompt string, registry *tool.Registry) *engine.Session {
	selection := chosenFor(settings, effectiveProvider, effectiveModel)
	return engine.NewReflectSessionForSettings(context.Background(), settings, selection, selection.Provider, selection.Model, systemPrompt, registry)
}

// newConfiguredReflectSession is the non-interactive command composition root.
// Interactive chat intentionally keeps its lightweight startup and deferred
// heavy configuration split; batch/daemon/ACP callers use this atomic path.
func newConfiguredReflectSession(settings reflectconfig.Settings, effectiveProvider, effectiveModel, systemPrompt string, registry *tool.Registry, sessionLogger *logger.Logger, maxTurnsOverride ...int) (*engine.Session, error) {
	return newConfiguredSessionInWorkspace("", settings, effectiveProvider, effectiveModel, systemPrompt, registry, sessionLogger, maxTurnsOverride...)
}

func newConfiguredSessionInWorkspace(cwd string, settings reflectconfig.Settings, effectiveProvider, effectiveModel, systemPrompt string, registry *tool.Registry, sessionLogger *logger.Logger, maxTurnsOverride ...int) (*engine.Session, error) {
	p, err := activeHarnessPlan()
	if err != nil {
		return nil, err
	}
	var sess *engine.Session
	if p.Choice("model") == "model.relay" {
		if err := checkPrivateProvider(settings, chosenFor(settings, effectiveProvider, effectiveModel)); err != nil {
			return nil, err
		}
		sess = newReflectSession(settings, effectiveProvider, effectiveModel, systemPrompt, registry)
	} else {
		client, provider, model, err := customHarnessBackend(p)
		if err != nil {
			return nil, err
		}
		sess = engine.NewSessionWithClient(client, provider, model, systemPrompt, registry, false)
	}
	if cwd != "" {
		sess.SetWorkingDir(cwd)
	}
	if sessionLogger != nil {
		sess.SetLogger(sessionLogger)
	}
	if err := configureSession(sess, settings, maxTurnsOverride...); err != nil {
		return nil, err
	}
	return sess, nil
}

// attachExtensions wires in-process extensions into sess, replacing the ones
// attached before: pre/post hooks on every tool call, including those of its
// sub-agents, and the session_start/prompt/session_end lifecycle events.
// Extension tools arrive separately, via registryForWorkspace.
func attachExtensions(sess *engine.Session, extRuntime *extruntime.Runtime) {
	sess.SetToolHooks(extRuntime.RegisterInterceptors)
	notify := func(event string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		extRuntime.Notify(ctx, event)
	}
	sess.SetLifecycleHook(notify)
	notify("session_start")
}

// loadExtensionRuntime loads global + project extensions for cwd when the
// workspace is trusted (global extensions always load). Returns nil when
// there are no extensions or the load fails.
func loadExtensionRuntime(cwd string) *extruntime.Runtime {
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	r := extruntime.New()
	// LoadAll loads global extensions unconditionally and project
	// extensions only when the workspace is trusted.
	if err := r.LoadAll(cwd); err != nil || len(r.Manifests()) == 0 {
		return nil
	}
	return r
}

// newConfiguredReflectSessionFactory is the shared composition seam for
// non-interactive protocol/server entry points. It owns registry creation and
// settings-based model selection while allowing each protocol to provide its
// own prompt and optional model override.
func newConfiguredReflectSessionFactory(settings reflectconfig.Settings, sessionLogger *logger.Logger) func(string, string, string, ...int) (*engine.Session, error) {
	return func(cwd, systemPrompt, modelOverride string, maxTurnsOverride ...int) (*engine.Session, error) {
		plan, err := activeHarnessPlan()
		if err != nil {
			return nil, err
		}
		if cwd == "" {
			cwd, err = os.Getwd()
			if err != nil {
				return nil, err
			}
		}
		registry, err := registryForWorkspace(plan, settings, cwd)
		if err != nil {
			return nil, err
		}
		effectiveModel, effectiveProvider := effectiveModelAndProvider(settings, modelOverride)
		return newConfiguredSessionInWorkspace(cwd, settings, effectiveProvider, effectiveModel, systemPrompt, registry, sessionLogger, maxTurnsOverride...)
	}
}

// prepareInteractiveSessionStartup applies only the cheap TUI startup slice.
// Transport rebuild and heavy memory setup remain deferred until the first
// real chat request in bootstrapSessionForChat.
func prepareInteractiveSessionStartup(sess *engine.Session, settings reflectconfig.Settings) error {
	syncSessionFromPersistedSelection(sess)
	sess.SetLogger(logger.New(io.Discard, logger.Error))
	return configureSessionStartup(sess, settings)
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func configureSession(sess *engine.Session, settings reflectconfig.Settings, maxTurnsOverride ...int) error {
	if err := configureSessionStartup(sess, settings, maxTurnsOverride...); err != nil {
		return err
	}
	configureSessionHeavy(sess)
	return nil
}

func configureSessionStartup(sess *engine.Session, settings reflectconfig.Settings, maxTurnsOverride ...int) error {
	p, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	if err := applySessionHarness(sess, p); err != nil {
		return err
	}
	sess.WireAgentTool()
	if p.Choice("tools") != "tools.ssh" {
		projectDir := sess.WorkingDir()
		if projectDir == "" {
			projectDir, err = os.Getwd()
			if err != nil {
				return fmt.Errorf("resolve project directory for permission rules: %w", err)
			}
		}
		_, extraDirs := reflectconfig.WorkspaceContextDirs(projectDir, addDirs)
		sess.SetAllowedDirs(extraDirs)
		if p.Enabled("extensions.hooks") {
			runtime := plugin.NewRuntime()
			if err := runtime.LoadComponents(projectDir, plugin.RuntimeComponents{Hooks: true}); err != nil {
				return fmt.Errorf("mount plugin hooks: %w", err)
			}
			sess.SetPluginHooks(runtime.LifecycleHooks())
		}
		exactRules := permissions.NewStableRuleStore(permissions.DefaultStableRulesPath(projectDir))
		if err := exactRules.Load(); err != nil {
			return fmt.Errorf("load persisted permission rules: %w", err)
		}
		sess.PermSvc().SetExactRuleStore(exactRules)
	}
	_ = sess.SetWorkMode(engine.WorkModeAct)
	// Auto-commit: CLI flag wins, else settings.auto_commit, default off.
	autoCommit := autoCommitFlag
	if !autoCommitFlag && settings.AutoCommit != nil {
		autoCommit = *settings.AutoCommit
	}
	sess.SetAutoCommit(autoCommit && p.Choice("tools") != "tools.ssh")
	// P1-4: agent-hunk attribution + shadow snapshots (per-turn, size-capped;
	// see hunkreview.BlindSpotNotice). Auto-ship stays opt-in, default off.
	if p.Choice("tools") != "tools.ssh" {
		sess.EnableHunkTracking()
	}
	if settings.ShipAutoCommit != nil && *settings.ShipAutoCommit && p.Choice("tools") != "tools.ssh" {
		sess.SetShipAutoCommit(true)
	}

	// Bounded post-edit verification (P1-5): settings-driven and opt-in
	// (auto_lint / auto_test, both default off). Never run local checks
	// for an SSH-workspace session — the workspace is remote there.
	verifyCfg := settings.VerifyLoopConfig()
	if p.Choice("tools") == "tools.ssh" {
		verifyCfg.AutoLint = false
		verifyCfg.AutoTest = false
	}
	sess.SetVerifyLoopConfig(verifyCfg)

	if err := applyPermissionSettings(sess, settings); err != nil {
		return err
	}

	if dryRunFlag {
		sess.PermSvc().SetDryRun(true)
	}
	effectiveMaxTurns := maxTurns
	if len(maxTurnsOverride) > 0 && maxTurnsOverride[0] > 0 {
		effectiveMaxTurns = maxTurnsOverride[0]
	}
	if err := sess.SetMaxTurns(effectiveMaxTurns); err != nil {
		return err
	}

	budget := maxBudgetUSD
	if budget == 0 && settings.MaxBudgetUSD > 0 {
		budget = settings.MaxBudgetUSD
	}
	if err := sess.SetMaxBudgetUSD(budget); err != nil {
		return err
	}
	sess.ApplyUsageSettings(settings.HourlyTokenLimit, settings.DailyTokenLimit, settings.SessionTokenLimit)
	if err := applyUsageLimitsSettings(sess, settings, budget); err != nil {
		return err
	}

	// Teach mode: augment system prompt with explanation instructions
	if teachMode {
		sess.AppendSystemContext("\n\n## Teaching Mode\n" + engine.TeachPromptAugment(teachDepth))
	}

	// Model cascade router: automatically routes tasks to optimal model tier
	roles := reflectmodel.DefaultRoles(sess.Model())
	if settings.ModelRoles != nil {
		roles = *settings.ModelRoles
	}
	cascade := branching.NewCascadeRouter(sess.Model(), roles)
	cascade.Enabled = true
	cascade.FrugalMode = settings.Frugal
	sess.LifecycleSvc().SetCascade(cascade)

	// Smart turn routing: opt-in cheap-simple / strong per-turn model choice.
	if settings.SmartRouting != nil {
		sess.LifecycleSvc().SetSmartRouting(settings.SmartRouting)
	}

	// Session lifecycle: self-improvement loop (learn from sessions)
	lc := &lifecycle.SessionLifecycle{
		Memory: &lifecycle.EvolvingMemoryAdapter{EM: memory.NewEvolvingMemory()},
	}
	// Skill distillation (top20 follow-up): opt-in via
	// settings.skill_distillation (default OFF — no store is constructed
	// and behaviour is unchanged). When enabled, complex successful
	// sessions distill through the approval-gated adapter; the approver
	// resolves the session's interactive AskUser callback at decision
	// time, so headless runs (no AskUserFn) deny by default and drafts
	// quarantine instead of auto-activating. Never wired for SSH
	// workspaces, which are headless by construction (like auto-commit
	// and hunk tracking above).
	if p.Choice("tools") != "tools.ssh" {
		if store := skillDistillationStore(sess, settings, skillApprovalFromAskUser(sess), nil); store != nil {
			lc.SkillStore = store
		}
	}
	sess.LifecycleSvc().SetLifecycle(lc)

	// Reflector: verbal self-reflection on tool failures (Reflexion-style)
	sess.LifecycleSvc().SetReflector(engine.NewReflector(sess, sess.Model()))

	// Few-shot learning: collect successful patterns from sessions
	sess.LifecycleSvc().SetFewShotStore(scaffold.NewFewShotStore())

	// Adaptive prompt: learn user preferences from corrections
	sess.LifecycleSvc().SetAdaptivePrompt(engine.NewAdaptivePrompt())

	if pct := settings.AutoCompactThresholdPct; pct > 0 {
		sess.SetAutoCompactThresholdPct(pct)
	}
	sess.EnsureAutoCompactor()

	// Single settings→mode resolution shared with permission inspection:
	// explicit/persisted choices migrate onto the three canonical modes,
	// and new installs get the one default (Semi-auto).
	sess.PermSvc().SetAutonomy(resolveAutonomyFromSettings(settings.Autonomy, settings.AutonomyExplicit))
	// CLI safety overrides saved settings: the explicit dangerous-skip flag
	// must not be silently downgraded by a persisted autonomy tier.
	if dangerouslySkipPermissions {
		sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	}

	// Classifier auto-approve (P1-1): opt-in only — settings.classifier_auto
	// AND REFLECT_CLASSIFIER_AUTO=1 must both be set. The seam is the Relay-
	// backed session classifier; a nil seam leaves the mode disabled so the
	// deterministic/prompt path is unchanged. Unattended marking happens at
	// the exec/daemon call sites, which know their context.
	if settings.ClassifierAuto && safety.ClassifierAutoEnvEnabled(os.Getenv) {
		if clf := engine.NewSessionAutoClassifier(sess); clf != nil {
			sess.PermSvc().ConfigureClassifierAuto(clf, settings.ClassifierAutoAllowDangerous, false)
		}
	}

	// Per-model thinking preference (Setup → Models Think column), with
	// provider-specific defaults (e.g. LongCat off).
	modelID := strings.TrimSpace(sess.Model())
	providerID := strings.TrimSpace(sess.Provider())
	sess.SetThinkingEnabled(reflectconfig.ResolveThinkingForModel(settings, modelID, providerID))

	if p.Choice("tools") == "tools.ssh" {
		disableLocalWorkspaceAutomation(sess)
	}

	// Non-fatal: a broken extension must never block session creation.
	if extRuntime := loadExtensionRuntime(sess.WorkingDir()); extRuntime != nil {
		attachExtensions(sess, extRuntime)
	}
	return nil
}

// applyPermissionSettings gives sess the user's permission rules and overrides.
// Setting the autonomy level later keeps them.
func applyPermissionSettings(sess *engine.Session, settings reflectconfig.Settings) error {
	if err := reflectconfig.CheckGlobalSettings(); err != nil {
		return err
	}
	allowSpecs := append(append([]string{}, settings.AutoAllow...), settings.AllowedTools...)
	allowSpecs = append(allowSpecs, parseToolListFromCLI(allowedToolsFlag)...)
	denySpecs := append([]string{}, settings.DisallowedTools...)
	denySpecs = append(denySpecs, parseToolListFromCLI(disallowedToolsFlag)...)
	perm := sess.PermSvc()
	if !perm.ReplaceSessionRules(allowSpecs, denySpecs) {
		return fmt.Errorf("initialize session permission rules: permission service unavailable")
	}
	perm.SetNeverAllow(settings.NeverAllow)
	perm.SetSpecAllowTests(settings.SpecAllowTests)
	perm.ApplyAutonomyOverrides(settings.AutonomyOverrides)
	return nil
}

// applyUsageLimitsSettings maps the settings usage_limits section (P1-11)
// onto the session's engine.UsageLimits. Unset section = unlimited (no
// behaviour change). max_cost_usd unifies with the legacy max_budget_usd:
// an explicit section value wins, otherwise max_budget_usd feeds the same
// engine cap. Exported within cmd so mission worker sessions draw from the
// same configuration (G17).
func applyUsageLimitsSettings(sess *engine.Session, settings reflectconfig.Settings, effectiveBudgetUSD float64) error {
	limits := usageLimitsFromSettings(settings, effectiveBudgetUSD)
	if limits.IsZero() {
		return nil
	}
	return sess.SetUsageLimits(limits)
}

// usageLimitsFromSettings builds engine.UsageLimits from settings,
// applying the max_budget_usd unification for the cost cap:
// effectiveBudgetUSD is the already-resolved legacy budget (CLI flag
// winning over settings.max_budget_usd, as in SetMaxBudgetUSD above).
func usageLimitsFromSettings(settings reflectconfig.Settings, effectiveBudgetUSD float64) engine.UsageLimits {
	limits := engine.UsageLimits{MaxCostUSD: effectiveBudgetUSD}
	if u := settings.UsageLimits; u != nil {
		limits.MaxSteps = u.MaxSteps
		limits.MaxRequests = u.MaxRequests
		limits.TokenBudget = u.TokenBudget
		limits.WallClock = time.Duration(u.WallClockSeconds) * time.Second
		limits.MaxToolCalls = u.MaxToolCalls
		if u.MaxCostUSD > 0 {
			limits.MaxCostUSD = u.MaxCostUSD
		}
		limits.MaxTurns = u.MaxTurns
		limits.ProjectTokenQuota = u.ProjectTokenQuota
		limits.ProjectCostQuotaUSD = u.ProjectCostQuotaUSD
		limits.AgentTokenQuota = u.AgentTokenQuota
		limits.AgentCostQuotaUSD = u.AgentCostQuotaUSD
		limits.QuotaWindow = time.Duration(u.QuotaWindowSeconds) * time.Second
	}
	return limits
}

func configureSessionHeavy(sess *engine.Session) {
	cwd := sess.WorkingDir()
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// Snapshot git repo setup is useful, but it should not block the first TUI frame.
	if harnessEnabled("snapshots.git") {
		snap := snapshot.New(cwd)
		if err := snap.Init(); err == nil {
			sess.SetSnapshots(snap)
		}
	}

	if !harnessEnabled("memory.project") {
		return
	}
	// Memory initialization touches persisted local state.
	enhancedMem := memory.NewEnhancedMemoryManager(cwd)
	sess.MemorySvc().SetMemory(enhancedMem)
	sess.MemorySvc().SetEnhanced(enhancedMem)
	// Use a real unique session ID (genID) rather than a fabricated
	// "session_<nanos>" placeholder — the persist ID may not be assigned
	// yet at this point in startup, but it must still be collision-safe
	// for the memory manager (LOW finding: fabricated session IDs).
	enhancedMem.StartSession(genID())
}

// bindChatSession wires TUI-only session metadata (persist id, compaction callbacks).
func bindChatSession(sess *engine.Session, sessionID string) {
	if sess == nil {
		return
	}
	if id := strings.TrimSpace(sessionID); id != "" {
		sess.SetPersistID(id)
	}
}

func validateRootFlags() error {
	if outputFormat != "text" && outputFormat != "json" && outputFormat != "stream-json" && outputFormat != "transcript" {
		return fmt.Errorf("--output-format must be one of: text, json, stream-json, transcript")
	}
	if inputFormat != "text" && inputFormat != "stream-json" {
		return fmt.Errorf("--input-format must be one of: text, stream-json")
	}
	if inputFormat == "stream-json" && outputFormat != "stream-json" {
		return fmt.Errorf("--input-format=stream-json requires --output-format=stream-json")
	}
	if continueFlag && resumeID != "" {
		return fmt.Errorf("--continue and --resume cannot be used together")
	}
	if sessionIDFlag != "" && (continueFlag || resumeID != "") && !forkSessionFlag {
		return fmt.Errorf("--session-id can only be used with --continue or --resume when --fork-session is also specified")
	}
	if maxTurns < 0 {
		return fmt.Errorf("--max-turns must be non-negative")
	}
	if maxBudgetUSD < 0 {
		return fmt.Errorf("--max-budget-usd must be non-negative")
	}
	if explicitSystemPrompt() && systemPromptFile != "" {
		return fmt.Errorf("cannot use both --system-prompt and --system-prompt-file")
	}
	if appendSystemPromptFlag != "" && appendSystemPromptFile != "" {
		return fmt.Errorf("cannot use both --append-system-prompt and --append-system-prompt-file")
	}
	return nil
}

func readPromptFromStdin(format string) (string, error) {
	info, err := os.Stdin.Stat()
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		return "", nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	if format == "stream-json" {
		return promptFromStreamJSON(data)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

func promptFromStreamJSON(data []byte) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	var parts []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		text, err := promptFromStreamJSONLine(line)
		if err != nil {
			return "", err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return strings.Join(parts, "\n"), nil
}

func promptFromStreamJSONLine(line string) (string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return "", fmt.Errorf("invalid stream-json input: %w", err)
	}

	eventType := jsonString(obj["type"])
	switch eventType {
	case "", "user", "user_message", "message", "prompt":
	default:
		return "", nil
	}
	for _, key := range []string{"prompt", "content", "text"} {
		if s := jsonString(obj[key]); s != "" {
			return s, nil
		}
	}
	if raw, ok := obj["message"]; ok {
		if s := jsonString(raw); s != "" {
			return s, nil
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) == nil {
			for _, key := range []string{"content", "text", "prompt"} {
				if s := jsonString(nested[key]); s != "" {
					return s, nil
				}
			}
		}
	}
	return "", nil
}

func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func parseToolListFromCLI(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	var result []string
	for _, value := range values {
		if value == "" {
			continue
		}
		var current strings.Builder
		depth := 0
		for _, r := range value {
			switch r {
			case '(':
				depth++
				current.WriteRune(r)
			case ')':
				if depth > 0 {
					depth--
				}
				current.WriteRune(r)
			case ',', ' ', '\t', '\n':
				if depth > 0 {
					current.WriteRune(r)
					continue
				}
				if spec := strings.TrimSpace(current.String()); spec != "" {
					result = append(result, spec)
				}
				current.Reset()
			default:
				current.WriteRune(r)
			}
		}
		if spec := strings.TrimSpace(current.String()); spec != "" {
			result = append(result, spec)
		}
	}
	return result
}

func filterAvailableTools(all []tool.Tool, toolsSpecified bool, toolSpecs []string, disallowedSpecs []string) ([]tool.Tool, error) {
	selected := all
	if toolsSpecified {
		if len(toolSpecs) == 0 {
			return nil, nil
		}
		if len(toolSpecs) == 1 && strings.EqualFold(toolSpecs[0], "default") {
			selected = all
		} else {
			var filtered []tool.Tool
			seen := make(map[string]bool)
			for _, spec := range toolSpecs {
				if strings.EqualFold(spec, "default") {
					for _, t := range all {
						if !seen[t.Name()] {
							filtered = append(filtered, t)
							seen[t.Name()] = true
						}
					}
					continue
				}
				match := findToolBySpec(all, spec)
				if match == nil {
					return nil, fmt.Errorf("unknown tool in --tools: %s", spec)
				}
				if !seen[match.Name()] {
					filtered = append(filtered, match)
					seen[match.Name()] = true
				}
			}
			selected = filtered
		}
	}

	for _, spec := range disallowedSpecs {
		if toolSpecHasPattern(spec) {
			continue
		}
		selected = removeToolBySpec(selected, spec)
	}
	return selected, nil
}

func findToolBySpec(tools []tool.Tool, spec string) tool.Tool {
	name := toolSpecName(spec)
	for _, t := range tools {
		if toolNameMatches(t, name) {
			return t
		}
	}
	return nil
}

func removeToolBySpec(tools []tool.Tool, spec string) []tool.Tool {
	name := toolSpecName(spec)
	out := tools[:0]
	for _, t := range tools {
		if !toolNameMatches(t, name) {
			out = append(out, t)
		}
	}
	return out
}

func toolNameMatches(t tool.Tool, name string) bool {
	if strings.EqualFold(t.Name(), name) {
		return true
	}
	aliased, ok := t.(tool.AliasedTool)
	if !ok {
		return false
	}
	for _, alias := range aliased.Aliases() {
		if strings.EqualFold(alias, name) {
			return true
		}
	}
	return false
}

func toolSpecName(spec string) string {
	spec = strings.TrimSpace(spec)
	if open := strings.Index(spec, "("); open >= 0 {
		return strings.TrimSpace(spec[:open])
	}
	return spec
}

func toolSpecHasPattern(spec string) bool {
	spec = strings.TrimSpace(spec)
	open := strings.Index(spec, "(")
	return open >= 0 && strings.HasSuffix(spec, ")") && strings.TrimSpace(spec[open+1:len(spec)-1]) != ""
}
