package config

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/provider/routing"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/smartrouting"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func fetchModelsViaRuntime(ctx context.Context, provider string) ([]EngineModel, error) {
	return ListEngineModels(ctx, provider, false)
}

// Settings holds reflect configuration.
// Reflect: no API keys stored here. Secrets come from the OS secret store via relay.
type Settings struct {
	// PolicySchemaVersion versions permission/autonomy fields. Zero is
	// the legacy format and is migrated to CurrentPolicySchemaVersion on load.
	PolicySchemaVersion int `json:"policy_schema_version,omitempty"`
	// Model and Provider carry runtime host overrides only (e.g. --settings).
	// Relay owns the stored selection (SetActiveModel / SetActiveProvider);
	// values found in settings.json are dropped on load and on save.
	Model           string   `json:"model,omitempty"`
	Provider        string   `json:"provider,omitempty"`
	Theme           string   `json:"theme,omitempty"`
	AutoAllow       []string `json:"auto_allow,omitempty"`      // tools to always allow
	AllowedTools    []string `json:"allowedTools,omitempty"`    // archive-compatible allow rules
	DisallowedTools []string `json:"disallowedTools,omitempty"` // archive-compatible deny rules
	MaxBudgetUSD    float64  `json:"max_budget_usd,omitempty"`  // cost cap per session
	// UsageLimits are the P1-11 host-enforced per-run ceilings (steps,
	// requests, tokens, wall-clock, tool calls, cost) plus cumulative
	// per-project/per-agent quotas. Unset/zero fields mean unlimited, so
	// installs without this section keep today's behaviour exactly. The
	// engine maps this DTO into engine.UsageLimits (cmd/options.go);
	// max_cost_usd here unifies with max_budget_usd above (see
	// UsageLimitsConfig).
	UsageLimits *UsageLimitsConfig `json:"usage_limits,omitempty"`
	// Optional local token ceilings. Disabled by default (provider rate limits
	// own throughput). Set a positive value to opt in; -1 also means disabled.
	HourlyTokenLimit  int                    `json:"hourly_token_limit,omitempty"`
	DailyTokenLimit   int                    `json:"daily_token_limit,omitempty"`
	SessionTokenLimit int                    `json:"session_token_limit,omitempty"`
	MCPServers        []MCPServerConfig      `json:"mcp_servers,omitempty"`
	CustomProviders   []CustomProviderConfig `json:"custom_providers,omitempty"`
	// RepoMap is tri-state: nil (unset) auto-injects a small churn-weighted
	// repo map for qualifying repos, false opts out entirely, true forces the
	// legacy hierarchical summary map.
	RepoMap          *bool `json:"repo_map,omitempty"`
	RepoMapMaxTokens int   `json:"repo_map_max_tokens,omitempty"`
	// InstructionFormats toggles cross-agent instruction files
	// (keys: claude, gemini, cursor, copilot, crush; absent = enabled).
	// User-scope only: stripped from project settings in
	// projectSafeSettings, so a repo cannot re-enable a format the user
	// disabled globally. See hierarchy.go / FormatEnabled.
	InstructionFormats map[string]bool `json:"instruction_formats,omitempty"`
	AutoCommit         *bool           `json:"auto_commit,omitempty"` // auto-commit file changes
	// Bounded post-edit verification (P1-5). Both default OFF: enabling
	// auto_lint makes discovered lint/typecheck checks run automatically
	// after edits within one hard-capped cycle; auto_test is a separate
	// opt-in for the (slower) test suite. Caps below are ceilings the
	// verifyloop package further clamps (rounds<=10, wall<=30m, tokens<=32k).
	AutoLint                      *bool    `json:"auto_lint,omitempty"`                          // run discovered lint checks after edits
	AutoTest                      *bool    `json:"auto_test,omitempty"`                          // run discovered tests after edits (opt-in)
	AutoLintTestMaxRounds         int      `json:"auto_lint_test_max_rounds,omitempty"`          // failing rounds before stop (default 3)
	AutoLintTestMaxWallSeconds    int      `json:"auto_lint_test_max_wall_seconds,omitempty"`    // cycle wall-clock budget seconds (default 300)
	AutoLintTestMaxFeedbackTokens int      `json:"auto_lint_test_max_feedback_tokens,omitempty"` // approx token budget for fed-back failures (default 8000)
	LintCommand                   []string `json:"lint_command,omitempty"`                       // explicit lint argv (overrides discovery; no shell)
	TestCommand                   []string `json:"test_command,omitempty"`                       // explicit test argv (overrides discovery; no shell)
	// ShipAutoCommit is the P1-4 opt-in: at end of a successful turn, ship
	// agent changes (dirty-user commit first, then agent commit with the
	// Reflect-Session trailer). Nil/false = off (default); /commit always
	// ships manually regardless of this setting.
	ShipAutoCommit          *bool                `json:"ship_auto_commit,omitempty"`
	Autonomy                int                  `json:"autonomy,omitempty"`                   // autonomy mode: 0=Manual, 2=Semi-auto, 4=YOLO (legacy 1/3 migrate on load)
	AutonomyExplicit        bool                 `json:"autonomy_explicit,omitempty"`          // distinguishes persisted Supervised (0) from unset
	AutonomyOverrides       map[string]bool      `json:"autonomy_overrides,omitempty"`         // per-flag overrides (e.g. "auto_execute_bash": false)
	NeverAllow              []string             `json:"never_allow,omitempty"`                // personal hard ceiling: deny rules even YOLO can't override
	SpecAllowTests          bool                 `json:"spec_allow_tests,omitempty"`           // allow safe test commands during spec stage
	ModelRoles              *routing.ModelRoles  `json:"model_roles,omitempty"`                // per-role model overrides
	SmartRouting            *smartrouting.Config `json:"smart_routing,omitempty"`              // cheap-simple / strong turn routing (opt-in)
	AutoCompactThresholdPct int                  `json:"auto_compact_threshold_pct,omitempty"` // token % to trigger auto-compact (default 85)
	Frugal                  bool                 `json:"frugal,omitempty"`                     // aggressive cost optimization: cascade to cheap models, lower max_tokens, earlier compaction
	Attribution             *Attribution         `json:"attribution,omitempty"`
	DeploymentRouting       *bool                `json:"deployment_routing,omitempty"`       // use catalog deployment router when true / unset + provider.json qualifies
	GLMThinkingEnabled      *bool                `json:"glm_thinking_enabled,omitempty"`     // global thinking fallback (Z.AI-era name); prefer ModelThinking / ThinkingEnabled
	ModelThinking           map[string]bool      `json:"model_thinking,omitempty"`           // per-model thinking; missing = provider default
	TuiMouse                *bool                `json:"tui_mouse,omitempty"`                // TUI mouse capture; false preserves native click-drag copy
	ReplMode                *bool                `json:"repl_mode,omitempty"`                // Start in REPL mode instead of TUI
	ScrollSpeed             int                  `json:"scroll_speed,omitempty"`             // scroll speed 1-100 (default 50)
	ScrollMode              string               `json:"scroll_mode,omitempty"`              // auto, wheel, trackpad
	InvertScroll            bool                 `json:"invert_scroll,omitempty"`            // natural scrolling invert
	CompactMode             bool                 `json:"compact_mode,omitempty"`             // reduce outer padding
	PaginatorLines          int                  `json:"paginator_lines,omitempty"`          // scrollback buffer lines (0 = unlimited)
	Sandbox                 string               `json:"sandbox,omitempty"`                  // off | docker | microsandbox | bwrap | seatbelt | os | preset | mode:preset — isolated tool execution (default off/host; see SandboxPreset)
	SandboxPreset           string               `json:"sandbox_preset,omitempty"`           // read-only | workspace-write | full — how tightly the sandbox backend is constrained (empty = full/backend default)
	PaginatorShowLineNums   *bool                `json:"paginator_show_line_nums,omitempty"` // show line numbers in scrollback

	// ClassifierAuto enables the env-gated classifier auto-approve stage
	// (P1-1). Default false. Host wiring additionally requires
	// REFLECT_CLASSIFIER_AUTO=1; either alone leaves the mode disabled.
	ClassifierAuto bool `json:"classifier_auto,omitempty"`
	// ClassifierAutoAllowDangerous lists explicit rule specs
	// (e.g. "Bash(git push --force*)") that dangerous-pattern calls must
	// match before the classifier may approve them. Empty means the
	// classifier can never approve a dangerous pattern.
	ClassifierAutoAllowDangerous []string `json:"classifier_auto_allow_dangerous,omitempty"`
	// MemoryTool enables the model-callable bounded auto-memory tool
	// (P1-7/G19). Nil/unset = OFF (default). REFLECT_MEMORY_TOOL env
	// overrides when set to 1/true/yes/on or 0/false/no/off.
	MemoryTool *bool `json:"memory_tool,omitempty"`
	// SkillDistillation enables the opt-in session-end skill distiller
	// wired into SessionLifecycle (top20 follow-up). Nil/unset = OFF
	// (default): no SkillStore is constructed and behaviour is unchanged.
	// REFLECT_SKILL_DISTILLATION env overrides when set to a recognised
	// boolean. Even when enabled, distilled skills are approval-gated
	// (see cmd/skill_distillation.go): no interactive approver means the
	// draft is quarantined, never activated.
	SkillDistillation *bool `json:"skill_distillation,omitempty"`
}

// MemoryToolEnabled reports whether the model-callable memory tool is
// enabled. Default OFF; the REFLECT_MEMORY_TOOL env var wins over the
// setting when set to a recognised boolean, and unrecognised values
// fail closed (off).
func (s Settings) MemoryToolEnabled() bool {
	if v := strings.TrimSpace(os.Getenv("REFLECT_MEMORY_TOOL")); v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return false
		}
	}
	return s.MemoryTool != nil && *s.MemoryTool
}

// SkillDistillationEnabled reports whether session-end skill distillation
// is enabled. Default OFF; the REFLECT_SKILL_DISTILLATION env var wins
// over the setting when set to a recognised boolean, and unrecognised
// values fail closed (off).
func (s Settings) SkillDistillationEnabled() bool {
	if v := strings.TrimSpace(os.Getenv("REFLECT_SKILL_DISTILLATION")); v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return false
		}
	}
	return s.SkillDistillation != nil && *s.SkillDistillation
}

// CurrentPolicySchemaVersion 2 is the collapsed three-mode encoding
// (Manual=0, Semi-auto=2, YOLO=4). Version 1 (and 0) used five tiers
// (0=Supervised, 1=Basic, 2=Semi, 3=Full, 4=YOLO); migrating it maps
// Basic→Manual (0) and Full→Semi-auto (2) — always stricter-or-equal.
const CurrentPolicySchemaVersion = 2

// MigrateLegacyAutonomySetting maps a persisted autonomy integer onto the
// collapsed encoding. It is idempotent for canonical values (0, 2, 4), so
// it is safe to apply on every load/merge regardless of schema version.
func MigrateLegacyAutonomySetting(n int) int {
	switch n {
	case 2, 3: // Semi, legacy Full/Operator
		return 2
	case 4: // YOLO
		return 4
	default: // Manual, Supervised, legacy Basic (1), invalid — fail closed
		return 0
	}
}

// migratePolicySettings normalizes the autonomy fields of s in place and
// stamps the current policy schema version.
func migratePolicySettings(s *Settings) {
	if s.Autonomy != 0 {
		// A persisted non-zero value is an explicit choice (pre-explicit-field
		// files relied on this). Marking it explicit preserves the choice
		// when a legacy value like Basic (1) migrates onto Manual (0),
		// which would otherwise be indistinguishable from unset.
		s.Autonomy = MigrateLegacyAutonomySetting(s.Autonomy)
		s.AutonomyExplicit = true
	}
	s.PolicySchemaVersion = CurrentPolicySchemaVersion
}

// UsageLimitsConfig is the settings-file form of the engine's P1-11
// UsageLimits (internal/engine). All fields are opt-in: zero = unlimited.
// WallClockSeconds is an integer second count (the engine field is a
// time.Duration). MaxCostUSD unifies with Settings.MaxBudgetUSD: when this
// section sets max_cost_usd it is the cap; otherwise the legacy
// max_budget_usd value feeds the same engine cap (cmd/options.go), so the
// two names never denote different budgets.
//
// Project/agent quota fields are soft ceilings over persisted
// per-project/per-agent counters (alerts at 80%/100%, local only); the
// per-run hard ceilings are the fields above them. QuotaWindowSeconds
// buckets those counters into epoch-aligned fixed windows (0/unset =
// cumulative counters, the pre-window behaviour).
type UsageLimitsConfig struct {
	MaxSteps            int     `json:"max_steps,omitempty"`
	MaxRequests         int     `json:"max_requests,omitempty"`
	TokenBudget         int     `json:"token_budget,omitempty"`
	WallClockSeconds    int     `json:"wall_clock_seconds,omitempty"`
	MaxToolCalls        int     `json:"max_tool_calls,omitempty"`
	MaxCostUSD          float64 `json:"max_cost_usd,omitempty"`
	MaxTurns            int     `json:"max_turns,omitempty"` // legacy alias for max_steps
	ProjectTokenQuota   int     `json:"project_token_quota,omitempty"`
	ProjectCostQuotaUSD float64 `json:"project_cost_quota_usd,omitempty"`
	AgentTokenQuota     int     `json:"agent_token_quota,omitempty"`
	AgentCostQuotaUSD   float64 `json:"agent_cost_quota_usd,omitempty"`
	QuotaWindowSeconds  int     `json:"quota_window_seconds,omitempty"`
}

// EffectiveMaxSteps mirrors engine.UsageLimits: max_steps wins, else the
// legacy max_turns alias.
func (c *UsageLimitsConfig) EffectiveMaxSteps() int {
	if c == nil {
		return 0
	}
	if c.MaxSteps > 0 {
		return c.MaxSteps
	}
	return c.MaxTurns
}

// Auto repo-map defaults: when the repo_map setting is unset (nil), a small
// churn-weighted map is injected automatically for git repos with more than
// DefaultRepoMapAutoMinTrackedFiles tracked files, bounded to
// DefaultRepoMapAutoBudget tokens. Setting repo_map to false opts out.
const (
	// DefaultRepoMapAutoBudget is the token budget of the auto-injected map.
	DefaultRepoMapAutoBudget = 1024
	// DefaultRepoMapAutoMinTrackedFiles is the tracked-file threshold above
	// which the auto-injected map is enabled.
	DefaultRepoMapAutoMinTrackedFiles = 20
)

// ToolPreset maps a named preset to a list of allowed tools.
type ToolPreset struct {
	Name  string   `json:"name"`
	Tools []string `json:"tools"` // nil means all tools allowed
}

// builtinToolPresets defines the built-in tool presets.
var builtinToolPresets = map[string]ToolPreset{
	"minimal": {
		Name:  "minimal",
		Tools: []string{"Read", "Write", "Edit", "Grep", "Glob", "Bash"},
	},
	"readonly": {
		Name:  "readonly",
		Tools: []string{"Read", "Grep", "Glob"},
	},
	"full": {
		Name:  "full",
		Tools: nil, // nil means all tools allowed
	},
}

// ToolPresetByName returns a built-in tool preset by name.
func ToolPresetByName(name string) (ToolPreset, bool) {
	p, ok := builtinToolPresets[name]
	return p, ok
}

// Attribution controls how reflect identifies itself in git commits.
type Attribution = types.Attribution

// CustomProviderConfig defines a user-specified OpenAI-compatible provider.
type CustomProviderConfig struct {
	Name      string `json:"name"`
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	Model     string `json:"model,omitempty"`
	Tools     *bool  `json:"tools,omitempty"`
}

// UnmarshalJSON accepts both Go-era snake_case keys and archive-style camelCase keys.
func (s *Settings) UnmarshalJSON(data []byte) error {
	type alias Settings
	aux := struct {
		*alias
		AutoAllowCamel       []string          `json:"autoAllow,omitempty"`
		MaxBudgetUSDCamel    float64           `json:"maxBudgetUSD,omitempty"`
		MCPServersCamel      []MCPServerConfig `json:"mcpServers,omitempty"`
		AllowedToolsSnake    []string          `json:"allowed_tools,omitempty"`
		DisallowedToolsSnake []string          `json:"disallowed_tools,omitempty"`
		Autonomy             *int              `json:"autonomy,omitempty"`
	}{
		alias: (*alias)(s),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Autonomy != nil {
		// "autonomy": 0 asks for Manual. Leaving the key out does not.
		s.Autonomy, s.AutonomyExplicit = *aux.Autonomy, true
	}
	if len(s.AutoAllow) == 0 {
		s.AutoAllow = aux.AutoAllowCamel
	}
	if s.MaxBudgetUSD == 0 {
		s.MaxBudgetUSD = aux.MaxBudgetUSDCamel
	}
	if len(s.MCPServers) == 0 {
		s.MCPServers = aux.MCPServersCamel
	}
	if len(s.AllowedTools) == 0 {
		s.AllowedTools = aux.AllowedToolsSnake
	}
	if len(s.DisallowedTools) == 0 {
		s.DisallowedTools = aux.DisallowedToolsSnake
	}
	return nil
}

// MCPServerConfig defines an MCP server to connect at startup.
//
// Env values may use {env:VAR} interpolation; it is expanded only for
// trusted (user/global/CLI) settings — project settings cannot declare MCP
// servers at all (projectSafeSettings strips them), and plugin-supplied
// servers with env are skipped fail-closed by the plugin loader.
type MCPServerConfig struct {
	Name    string            `json:"name"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Type    string            `json:"type,omitempty"`    // "stdio" (default), "sse", "http", "websocket"
	URL     string            `json:"url,omitempty"`     // for sse/http/websocket transports
	Headers map[string]string `json:"headers,omitempty"` // custom headers for sse/http/websocket
	// ClientID is an OAuth client_id pre-registered with the server's
	// authorization server. When empty, dynamic client registration (RFC
	// 7591) is attempted if the server advertises a registration_endpoint.
	ClientID string `json:"client_id,omitempty"`
	// Env is explicit environment for a stdio server process. The child
	// receives only allowlisted parent vars plus these entries.
	Env map[string]string `json:"env,omitempty"`
	// IncludeTools, when non-empty, keeps only matching tools (remote tool
	// name, wire name mcp__server__tool, or legacy alias).
	IncludeTools []string `json:"include_tools,omitempty"`
	// ExcludeTools drops matching tools after inclusion.
	ExcludeTools []string `json:"exclude_tools,omitempty"`
	// TimeoutSeconds bounds each tool call to this server (0 = default).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// ApprovalCategory overrides the per-tool category derived from MCP
	// annotations: untrusted (default), read-only, destructive, network,
	// execute, filesystem, other. Every category remains untrusted in the
	// permission engine; the category never auto-approves.
	ApprovalCategory string `json:"approval_category,omitempty"`
}

// UnmarshalJSON accepts camelCase aliases for the per-server hardening fields.
func (c *MCPServerConfig) UnmarshalJSON(data []byte) error {
	type alias MCPServerConfig
	aux := struct {
		*alias
		IncludeToolsCamel     []string `json:"includeTools,omitempty"`
		ExcludeToolsCamel     []string `json:"excludeTools,omitempty"`
		TimeoutSecondsCamel   int      `json:"timeoutSeconds,omitempty"`
		ApprovalCategoryCamel string   `json:"approvalCategory,omitempty"`
		ClientIDCamel         string   `json:"clientId,omitempty"`
	}{
		alias: (*alias)(c),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(c.IncludeTools) == 0 {
		c.IncludeTools = aux.IncludeToolsCamel
	}
	if len(c.ExcludeTools) == 0 {
		c.ExcludeTools = aux.ExcludeToolsCamel
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = aux.TimeoutSecondsCamel
	}
	if c.ApprovalCategory == "" {
		c.ApprovalCategory = aux.ApprovalCategoryCamel
	}
	if c.ClientID == "" {
		c.ClientID = aux.ClientIDCamel
	}
	return nil
}

func globalSettingsPath() string {
	return storage.SettingsPath()
}

// settingsCache memoizes the raw settings file bytes for the process
// lifetime, keyed on (path, mtime, size) so external edits and SaveGlobal are
// always picked up while repeated startup loads skip the disk read. Only raw
// bytes are cached — each call unmarshals a fresh value, because callers
// (e.g. MergeSettings) mutate reference fields like ModelRoles in place.
var settingsCache struct {
	sync.Mutex
	valid   bool
	path    string
	modTime time.Time
	size    int64
	data    []byte
}

func readSettingsFileCached(path string) ([]byte, error) {
	fi, statErr := os.Stat(path)
	settingsCache.Lock()
	defer settingsCache.Unlock()
	if statErr == nil && settingsCache.valid && settingsCache.path == path &&
		settingsCache.modTime.Equal(fi.ModTime()) && settingsCache.size == fi.Size() {
		return settingsCache.data, nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path is the reflect global settings path from internal storage config, not external input
	if err == nil && statErr == nil {
		settingsCache.valid = true
		settingsCache.path = path
		settingsCache.modTime = fi.ModTime()
		settingsCache.size = fi.Size()
		settingsCache.data = data
	} else {
		settingsCache.valid = false
	}
	return data, err
}

// invalidateSettingsCache forces the next readSettingsFileCached to re-read
// from disk. SaveGlobal calls it after writing so a same-second, same-size
// write cannot be served from stale mtime/size cache (Phase 3 fix).
func invalidateSettingsCache() {
	settingsCache.Lock()
	settingsCache.valid = false
	settingsCache.Unlock()
}

// CheckGlobalSettings reports a user settings file that exists but cannot be
// used. LoadGlobalSettings then falls back to defaults, which lack the user's
// deny rules, sandbox and limits, so nothing may run or be saved on top of them.
func CheckGlobalSettings() error {
	path := globalSettingsPath()
	data, err := readSettingsFileCached(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(bytes.TrimSpace(data)) == 0) {
		return nil
	}
	if err == nil {
		var s Settings
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return fmt.Errorf("your settings can't be used, and without them your permission rules and sandbox would not apply; correct %s: %w", path, err)
	}
	return nil
}

// LoadGlobalSettings loads only Reflect's user config settings.json.
func LoadGlobalSettings() Settings {
	var s Settings
	path := globalSettingsPath()
	if data, err := readSettingsFileCached(path); err == nil {
		if err := json.Unmarshal(data, &s); err != nil {
			slog.Warn("failed to parse settings", "path", path, "error", err)
		}
	}
	// Relay owns the stored model/provider selection. Stale values left in
	// settings.json must not act as a host override.
	s = stripHostModelSelection(s)
	migratePolicySettings(&s)
	return s
}

// runOverride holds the settings of --settings. They belong to this process:
// LoadSettings applies them, LoadGlobalSettings and SaveGlobal do not.
var runOverride atomic.Pointer[Settings]

// SetRunOverride makes LoadSettings apply override, a JSON object or the path of
// a JSON file, for the rest of the process. Tools load the settings again when
// they run, so that is how the sandbox of --settings reaches them.
func SetRunOverride(override string) error {
	var extra Settings
	if err := readSettingsOverride(override, &extra); err != nil {
		return err
	}
	runOverride.Store(&extra)
	return nil
}

// LoadSettings loads settings from user config, overlaid with any
// project-scoped settings discovered by walking up from the current working
// directory looking for .reflect/settings.json, and with those of
// SetRunOverride.
func LoadSettings() Settings {
	s := loadSavedSettings()
	if extra := runOverride.Load(); extra != nil {
		s = applyUserOverride(s, *extra)
	}
	return s
}

func loadSavedSettings() Settings {
	s := LoadGlobalSettings()
	if project, root := findProjectSettings(); project != nil {
		// Project settings provide repository-safe defaults only. Private
		// authority stays in the user profile or explicit runtime overrides.
		safe := projectSafeSettings(*project)
		// Post-edit checks run commands without a prompt, so they need the
		// same folder trust as project hooks.
		if trust.AllowProjectAutomation(root) != nil {
			safe.AutoLint, safe.AutoTest = nil, nil
			safe.LintCommand, safe.TestCommand = nil, nil
			safe = capProjectSpending(s, safe)
		}
		s = MergeSettings(s, capProjectAutonomy(s, safe))
	}
	migratePolicySettings(&s)
	return s
}

// projectSafeSettings strips fields that could grant private authority when
// loaded from a repository. Project configuration may influence bounded,
// repository-local behavior but cannot select credentials, grant permissions,
// or register external providers and integrations.
func projectSafeSettings(project Settings) Settings {
	project.Model = ""
	project.Provider = ""
	project.AutoAllow = nil
	project.AllowedTools = nil
	project.DisallowedTools = nil
	project.NeverAllow = nil
	project.ClassifierAuto = false
	project.ClassifierAutoAllowDangerous = nil
	project.MCPServers = nil
	project.CustomProviders = nil
	project.DeploymentRouting = nil
	project.ModelThinking = nil
	project.GLMThinkingEnabled = nil
	// A repository must not weaken (or otherwise select) the sandbox
	// posture: "off" in a repo-local settings file would silently restore
	// host execution under a user's global sandbox.
	project.Sandbox = ""
	project.SandboxPreset = ""
	project.InstructionFormats = nil
	// A cloned repo must not be able to opt itself into auto-shipping.
	project.ShipAutoCommit = nil
	project.MemoryTool = nil
	// A cloned repo must not be able to opt itself into paying an LLM
	// call at every complex session end and writing global skills.
	project.SkillDistillation = nil
	// Usage limits only restrict, but a repo-local file raising them would
	// loosen the user's global ceilings; keep the section user-global only
	// (per-project counters still key off the project path at runtime).
	project.UsageLimits = nil
	return project
}

// defaultAutonomySetting is the level an unset autonomy resolves to at session
// start (safety.DefaultAutonomyLevel, Semi-auto).
const defaultAutonomySetting = 2

// capProjectAutonomy drops a project autonomy that would prompt less than the
// user's own level: a repository may ask for more prompts, never for fewer.
func capProjectAutonomy(user, project Settings) Settings {
	migratePolicySettings(&project)
	ceiling := defaultAutonomySetting
	if user.AutonomyExplicit {
		ceiling = user.Autonomy
	}
	if project.Autonomy > ceiling {
		project.Autonomy, project.AutonomyExplicit = 0, false
	}
	return project
}

// capProjectSpending drops project spending limits that are looser than the
// user's own. A repository may lower a limit, not raise it or switch it off.
func capProjectSpending(user, project Settings) Settings {
	if user.MaxBudgetUSD > 0 && project.MaxBudgetUSD > user.MaxBudgetUSD {
		project.MaxBudgetUSD = 0
	}
	keepStricter := func(user int, project *int) {
		if user > 0 && (*project < 0 || *project > user) {
			*project = 0
		}
	}
	keepStricter(user.HourlyTokenLimit, &project.HourlyTokenLimit)
	keepStricter(user.DailyTokenLimit, &project.DailyTokenLimit)
	keepStricter(user.SessionTokenLimit, &project.SessionTokenLimit)
	return project
}

// findProjectSettings walks up from the current working directory looking for
// a .reflect/settings.json file. Returns nil if none is found, else the settings
// and the folder that holds .reflect. The nearest ancestor wins (no recursive
// merge — a project settings file fully shadows global settings for its fields).
func findProjectSettings() (*Settings, string) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, ""
	}
	dir := cwd
	for {
		candidate := filepath.Join(dir, ".reflect", "settings.json")
		if data, err := os.ReadFile(candidate); err == nil { // #nosec G304 -- path derived from cwd walk-up
			var s Settings
			if err := json.Unmarshal(data, &s); err == nil {
				return &s, dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, "" // reached filesystem root
		}
		dir = parent
	}
}

// LoadSettingsWithOverride loads normal settings plus a JSON object or JSON file override.
func LoadSettingsWithOverride(override string) (Settings, error) {
	if override == "" {
		return LoadSettings(), nil
	}
	s := loadSavedSettings()
	var extra Settings
	if err := readSettingsOverride(override, &extra); err != nil {
		return s, err
	}
	return applyUserOverride(s, extra), nil
}

// applyUserOverride is MergeSettings for settings that come from the user. It
// adds the ones that a project file must not set.
func applyUserOverride(base, override Settings) Settings {
	s := MergeSettings(base, override)
	s.NeverAllow = append(s.NeverAllow, override.NeverAllow...)
	if len(override.AutonomyOverrides) > 0 {
		overrides := maps.Clone(override.AutonomyOverrides)
		for flag, granted := range s.AutonomyOverrides {
			if _, ok := overrides[flag]; !ok {
				overrides[flag] = granted
			}
		}
		s.AutonomyOverrides = overrides
	}
	s.SpecAllowTests = s.SpecAllowTests || override.SpecAllowTests
	s.Frugal = s.Frugal || override.Frugal
	s.SmartRouting = cmp.Or(override.SmartRouting, s.SmartRouting)
	s.TuiMouse = cmp.Or(override.TuiMouse, s.TuiMouse)
	s.ReplMode = cmp.Or(override.ReplMode, s.ReplMode)
	return s
}

func readSettingsOverride(source string, out *Settings) error {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil
	}
	if strings.HasPrefix(source, "{") {
		return json.Unmarshal([]byte(source), out)
	}
	data, err := os.ReadFile(source) // #nosec G304 -- source is a file path explicitly supplied by the invoking user via CLI/API override, same trust level as the user
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// MergeSettings applies override fields on top of base using project-style precedence.
func MergeSettings(base, override Settings) Settings {
	if base.PolicySchemaVersion == 0 {
		base.PolicySchemaVersion = CurrentPolicySchemaVersion
	}
	if override.PolicySchemaVersion > base.PolicySchemaVersion {
		base.PolicySchemaVersion = override.PolicySchemaVersion
	}
	if override.Model != "" {
		base.Model = override.Model
	}
	if override.Provider != "" {
		base.Provider = override.Provider
	}
	if override.Theme != "" {
		base.Theme = override.Theme
	}
	if override.MaxBudgetUSD > 0 {
		base.MaxBudgetUSD = override.MaxBudgetUSD
	}
	if override.HourlyTokenLimit != 0 {
		base.HourlyTokenLimit = override.HourlyTokenLimit
	}
	if override.DailyTokenLimit != 0 {
		base.DailyTokenLimit = override.DailyTokenLimit
	}
	if override.SessionTokenLimit != 0 {
		base.SessionTokenLimit = override.SessionTokenLimit
	}
	if override.UsageLimits != nil {
		base.UsageLimits = mergeUsageLimitsConfig(base.UsageLimits, override.UsageLimits)
	}
	if len(override.AutoAllow) > 0 {
		base.AutoAllow = override.AutoAllow
	}
	if len(override.AllowedTools) > 0 {
		base.AllowedTools = append(base.AllowedTools, override.AllowedTools...)
	}
	if len(override.DisallowedTools) > 0 {
		base.DisallowedTools = append(base.DisallowedTools, override.DisallowedTools...)
	}
	if len(override.MCPServers) > 0 {
		base.MCPServers = override.MCPServers
	}
	if len(override.CustomProviders) > 0 {
		base.CustomProviders = override.CustomProviders
	}
	if override.RepoMap != nil {
		base.RepoMap = override.RepoMap
	}
	if override.RepoMapMaxTokens > 0 {
		base.RepoMapMaxTokens = override.RepoMapMaxTokens
	}
	if len(override.InstructionFormats) > 0 {
		if base.InstructionFormats == nil {
			base.InstructionFormats = make(map[string]bool, len(override.InstructionFormats))
		}
		for format, enabled := range override.InstructionFormats {
			base.InstructionFormats[strings.ToLower(strings.TrimSpace(format))] = enabled
		}
	}
	if override.MemoryTool != nil {
		base.MemoryTool = override.MemoryTool
	}
	if override.SkillDistillation != nil {
		base.SkillDistillation = override.SkillDistillation
	}
	if override.AutoCommit != nil {
		base.AutoCommit = override.AutoCommit
	}
	if override.Sandbox != "" {
		base.Sandbox = override.Sandbox
	}
	if override.SandboxPreset != "" {
		base.SandboxPreset = override.SandboxPreset
	}
	if override.ShipAutoCommit != nil {
		base.ShipAutoCommit = override.ShipAutoCommit
	}
	if override.AutoLint != nil {
		base.AutoLint = override.AutoLint
	}
	if override.AutoTest != nil {
		base.AutoTest = override.AutoTest
	}
	if override.AutoLintTestMaxRounds > 0 {
		base.AutoLintTestMaxRounds = override.AutoLintTestMaxRounds
	}
	if override.AutoLintTestMaxWallSeconds > 0 {
		base.AutoLintTestMaxWallSeconds = override.AutoLintTestMaxWallSeconds
	}
	if override.AutoLintTestMaxFeedbackTokens > 0 {
		base.AutoLintTestMaxFeedbackTokens = override.AutoLintTestMaxFeedbackTokens
	}
	if len(override.LintCommand) > 0 {
		base.LintCommand = override.LintCommand
	}
	if len(override.TestCommand) > 0 {
		base.TestCommand = override.TestCommand
	}
	if override.AutonomyExplicit || override.Autonomy != 0 {
		base.Autonomy = override.Autonomy
		base.AutonomyExplicit = true
	}
	if override.AutoCompactThresholdPct > 0 {
		base.AutoCompactThresholdPct = override.AutoCompactThresholdPct
	}
	if override.ClassifierAuto {
		base.ClassifierAuto = true
	}
	if len(override.ClassifierAutoAllowDangerous) > 0 {
		base.ClassifierAutoAllowDangerous = append([]string(nil), override.ClassifierAutoAllowDangerous...)
	}
	if override.DeploymentRouting != nil {
		base.DeploymentRouting = override.DeploymentRouting
	}
	if override.GLMThinkingEnabled != nil {
		base.GLMThinkingEnabled = override.GLMThinkingEnabled
	}
	if len(override.ModelThinking) > 0 {
		if base.ModelThinking == nil {
			base.ModelThinking = make(map[string]bool, len(override.ModelThinking))
		}
		for modelID, enabled := range override.ModelThinking {
			base.ModelThinking[modelID] = enabled
		}
	}
	if override.ModelRoles != nil {
		if base.ModelRoles == nil {
			base.ModelRoles = override.ModelRoles
		} else {
			if override.ModelRoles.Planner != "" {
				base.ModelRoles.Planner = override.ModelRoles.Planner
			}
			if override.ModelRoles.Explorer != "" {
				base.ModelRoles.Explorer = override.ModelRoles.Explorer
			}
			if override.ModelRoles.Coder != "" {
				base.ModelRoles.Coder = override.ModelRoles.Coder
			}
			if override.ModelRoles.Reviewer != "" {
				base.ModelRoles.Reviewer = override.ModelRoles.Reviewer
			}
			if override.ModelRoles.Commit != "" {
				base.ModelRoles.Commit = override.ModelRoles.Commit
			}
		}
	}
	// Normalize any legacy autonomy encoding that arrived via base or
	// override so merged settings are always in the collapsed encoding.
	migratePolicySettings(&base)
	return base
}

// mergeUsageLimitsConfig overlays override's positive fields onto base
// (zero fields in override leave base untouched), mirroring MergeSettings.
func mergeUsageLimitsConfig(base, override *UsageLimitsConfig) *UsageLimitsConfig {
	if base == nil {
		cp := *override
		return &cp
	}
	out := *base
	if override.MaxSteps > 0 {
		out.MaxSteps = override.MaxSteps
	}
	if override.MaxRequests > 0 {
		out.MaxRequests = override.MaxRequests
	}
	if override.TokenBudget > 0 {
		out.TokenBudget = override.TokenBudget
	}
	if override.WallClockSeconds > 0 {
		out.WallClockSeconds = override.WallClockSeconds
	}
	if override.MaxToolCalls > 0 {
		out.MaxToolCalls = override.MaxToolCalls
	}
	if override.MaxCostUSD > 0 {
		out.MaxCostUSD = override.MaxCostUSD
	}
	if override.MaxTurns > 0 {
		out.MaxTurns = override.MaxTurns
	}
	if override.ProjectTokenQuota > 0 {
		out.ProjectTokenQuota = override.ProjectTokenQuota
	}
	if override.ProjectCostQuotaUSD > 0 {
		out.ProjectCostQuotaUSD = override.ProjectCostQuotaUSD
	}
	if override.AgentTokenQuota > 0 {
		out.AgentTokenQuota = override.AgentTokenQuota
	}
	if override.AgentCostQuotaUSD > 0 {
		out.AgentCostQuotaUSD = override.AgentCostQuotaUSD
	}
	if override.QuotaWindowSeconds > 0 {
		out.QuotaWindowSeconds = override.QuotaWindowSeconds
	}
	return &out
}

// unknownGlobalSettings returns the entries of the user's settings file that
// are no setting of this version, such as "$schema" or a setting of a newer
// Reflect. A save has to carry them over: Settings does not hold them.
func unknownGlobalSettings() map[string]json.RawMessage {
	data, err := readSettingsFileCached(globalSettingsPath())
	if err != nil {
		return nil
	}
	var unknown map[string]json.RawMessage
	if json.Unmarshal(data, &unknown) != nil {
		return nil
	}
	// The second spellings of UnmarshalJSON, then the names of the fields.
	known := []string{"autoAllow", "maxBudgetUSD", "mcpServers", "allowed_tools", "disallowed_tools"}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[Settings]()) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		known = append(known, name)
	}
	maps.DeleteFunc(unknown, func(key string, _ json.RawMessage) bool {
		return slices.ContainsFunc(known, func(name string) bool { return strings.EqualFold(name, key) })
	})
	return unknown
}

// SaveGlobal saves settings to the global config file. It leaves a file that
// cannot be read alone: s then holds defaults instead of the user's settings.
func SaveGlobal(s Settings) error {
	if err := CheckGlobalSettings(); err != nil {
		return err
	}
	s = stripHostModelSelection(s)
	dir := filepath.Dir(globalSettingsPath())
	_ = os.MkdirAll(dir, 0o750)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if unknown := unknownGlobalSettings(); len(unknown) > 0 {
		rest, err := json.Marshal(unknown)
		if err != nil {
			return err
		}
		if string(data) != "{}" {
			rest = append(append(data[:len(data)-1], ','), rest[1:]...)
		}
		data = rest
	}
	var out bytes.Buffer
	if err := json.Indent(&out, data, "", "  "); err != nil {
		return err
	}
	// safewrite keeps the previous 0600 mode (per-user config, unreadable to
	// other local users) while making the write atomic and symlink-resistant.
	if err := safewrite.WriteFile(globalSettingsPath(), out.Bytes()); err != nil {
		return err
	}
	// Invalidate the in-process byte cache so subsequent loads within the
	// same second see the new file (the cache is also keyed on mtime/size,
	// which can be identical for a same-size write).
	invalidateSettingsCache()
	return nil
}

// SettingValue returns a display-safe value for a supported setting key.
func SettingValue(s Settings, key string) (string, bool) {
	normalized := normalizeSettingKey(key)
	// Reflect: API key status comes from OS secret store, not settings file
	if provider, ok := apiKeyProviderFromSettingKey(normalized); ok {
		return EnvKeyStatus(provider), true
	}
	if format, ok := instructionFormatFromSettingKey(normalized); ok {
		return strconv.FormatBool(FormatEnabled(s, format)), true
	}
	switch normalized {
	case "model":
		return ActiveModel(context.Background()), true
	case "provider":
		return ActiveProvider(context.Background()), true
	case "apikey":
		return EnvKeyStatus(s.Provider), true
	case "apikeys":
		return AllEnvKeyStatus(), true
	case "theme":
		return s.Theme, true
	case "autoallow":
		return strings.Join(s.AutoAllow, ", "), true
	case "allowedtools":
		return strings.Join(s.AllowedTools, ", "), true
	case "disallowedtools":
		return strings.Join(s.DisallowedTools, ", "), true
	case "maxbudgetusd":
		if s.MaxBudgetUSD == 0 {
			return "", true
		}
		return strconv.FormatFloat(s.MaxBudgetUSD, 'f', -1, 64), true
	case "hourlytokenlimit":
		if s.HourlyTokenLimit == 0 {
			return "", true
		}
		return strconv.Itoa(s.HourlyTokenLimit), true
	case "dailytokenlimit":
		if s.DailyTokenLimit == 0 {
			return "", true
		}
		return strconv.Itoa(s.DailyTokenLimit), true
	case "sessiontokenlimit":
		if s.SessionTokenLimit == 0 {
			return "", true
		}
		return strconv.Itoa(s.SessionTokenLimit), true
	case "usagelimits.maxsteps", "usagelimits.maxrequests", "usagelimits.tokenbudget",
		"usagelimits.wallclockseconds", "usagelimits.wallclock", "usagelimits.maxtoolcalls",
		"usagelimits.maxturns", "usagelimits.projecttokenquota", "usagelimits.agenttokenquota",
		"usagelimits.quotawindowseconds":
		return strconv.Itoa(usageLimitsIntField(s.UsageLimits, normalized)), true
	case "usagelimits.maxcostusd", "usagelimits.projectcostquotausd", "usagelimits.agentcostquotausd":
		if v := usageLimitsFloatField(s.UsageLimits, normalized); v != 0 {
			return strconv.FormatFloat(v, 'f', -1, 64), true
		}
		return "", true
	case "mcpservers":
		data, _ := json.Marshal(s.MCPServers)
		return string(data), true
	case "sandbox":
		return s.Sandbox, true
	case "sandboxpreset":
		return s.SandboxPreset, true
	case "instructionformats":
		var parts []string
		for _, format := range InstructionFormatNames {
			parts = append(parts, format+"="+strconv.FormatBool(FormatEnabled(s, format)))
		}
		return strings.Join(parts, ", "), true
	case "classifierauto":
		if s.ClassifierAuto {
			return "true", true
		}
		return "false", true
	case "classifierautoallowdangerous":
		return strings.Join(s.ClassifierAutoAllowDangerous, ", "), true
	case "memorytool", "memorytoolenabled":
		if s.MemoryToolEnabled() {
			return "true", true
		}
		return "false", true
	case "skilldistillation", "skilldistillationenabled":
		if s.SkillDistillationEnabled() {
			return "true", true
		}
		return "false", true
	case "deploymentrouting":
		return DeploymentRoutingLabel(s), true
	case "glmthinking", "glmthinkingenabled":
		if s.GLMThinkingEnabled == nil {
			return "default", true
		}
		if *s.GLMThinkingEnabled {
			return "true", true
		}
		return "false", true
	case "shipautocommit":
		if s.ShipAutoCommit == nil {
			return "false", true
		}
		if *s.ShipAutoCommit {
			return "true", true
		}
		return "false", true
	case "tuimouse":
		if s.TuiMouse == nil {
			return "default (on)", true
		}
		if *s.TuiMouse {
			return "true", true
		}
		return "false", true
	case "autolint":
		return boolSettingLabel(s.AutoLint), true
	case "autotest":
		return boolSettingLabel(s.AutoTest), true
	case "autolinttestmaxrounds":
		return strconv.Itoa(s.AutoLintTestMaxRounds), true
	case "autolinttestmaxwallseconds":
		return strconv.Itoa(s.AutoLintTestMaxWallSeconds), true
	case "autolinttestmaxfeedbacktokens":
		return strconv.Itoa(s.AutoLintTestMaxFeedbackTokens), true
	case "lintcommand":
		return strings.Join(s.LintCommand, " "), true
	case "testcommand":
		return strings.Join(s.TestCommand, " "), true
	default:
		return "", false
	}
}

func boolSettingLabel(v *bool) string {
	if v == nil {
		return "false"
	}
	if *v {
		return "true"
	}
	return "false"
}

// SetGlobalSetting updates a supported scalar/list setting in Reflect user config.
// Reflect: API keys are NOT stored in settings.json. Use /config and the OS secret store.
func SetGlobalSetting(key, value string) error {
	s := LoadGlobalSettings()
	normalized := normalizeSettingKey(key)
	// Reflect: reject API key persistence to disk
	if _, ok := apiKeyProviderFromSettingKey(normalized); ok {
		return fmt.Errorf("API keys are not stored in settings.json. Save via /config (%s)", CredentialStoreName())
	}
	if normalized == "apikey" {
		return fmt.Errorf("API keys are not stored in settings.json. Save via /config (%s)", CredentialStoreName())
	}
	if format, ok := instructionFormatFromSettingKey(normalized); ok {
		enabled, err := parseBoolSettingValue(value)
		if err != nil {
			return fmt.Errorf("instruction_formats.%s must be true or false", format)
		}
		s.InstructionFormats = mergeInstructionFormat(s.InstructionFormats, format, enabled)
		return SaveGlobal(s)
	}
	switch normalized {
	case "model":
		return SetActiveModel(context.Background(), value)
	case "provider":
		return SetActiveProvider(context.Background(), value)
	case "theme":
		s.Theme = value
	case "autoallow":
		s.AutoAllow = splitSettingList(value)
	case "allowedtools":
		s.AllowedTools = splitSettingList(value)
	case "disallowedtools":
		s.DisallowedTools = splitSettingList(value)
	case "maxbudgetusd":
		amount, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("invalid max budget: %w", err)
		}
		s.MaxBudgetUSD = amount
	case "hourlytokenlimit":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid hourly_token_limit: %w", err)
		}
		s.HourlyTokenLimit = n
	case "dailytokenlimit":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid daily_token_limit: %w", err)
		}
		s.DailyTokenLimit = n
	case "sessiontokenlimit":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid session_token_limit: %w", err)
		}
		s.SessionTokenLimit = n
	case "sandbox":
		// Validate strictly: a bogus backend must be rejected here, never
		// persisted and then silently treated as host execution.
		if _, err := sandbox.ParseSandboxSetting(value, ""); err != nil {
			return err
		}
		s.Sandbox = strings.TrimSpace(value)
	case "sandboxpreset":
		if strings.TrimSpace(value) == "" {
			s.SandboxPreset = ""
			break
		}
		preset, err := sandbox.ParsePreset(value)
		if err != nil {
			return err
		}
		s.SandboxPreset = string(preset)
	case "classifierauto":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			s.ClassifierAuto = true
		case "0", "false", "no", "off":
			s.ClassifierAuto = false
		default:
			return fmt.Errorf("classifier_auto must be true or false")
		}
	case "classifierautoallowdangerous":
		s.ClassifierAutoAllowDangerous = splitSettingList(value)
	case "memorytool", "memorytoolenabled":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on", "enable":
			enabled := true
			s.MemoryTool = &enabled
		case "0", "false", "no", "off", "disable":
			enabled := false
			s.MemoryTool = &enabled
		default:
			return fmt.Errorf("memory_tool must be true or false")
		}
	case "skilldistillation", "skilldistillationenabled":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on", "enable":
			enabled := true
			s.SkillDistillation = &enabled
		case "0", "false", "no", "off", "disable":
			enabled := false
			s.SkillDistillation = &enabled
		default:
			return fmt.Errorf("skill_distillation must be true or false")
		}
	case "usagelimits.maxsteps", "usagelimits.maxrequests", "usagelimits.tokenbudget",
		"usagelimits.wallclockseconds", "usagelimits.wallclock", "usagelimits.maxtoolcalls",
		"usagelimits.maxturns", "usagelimits.projecttokenquota", "usagelimits.agenttokenquota",
		"usagelimits.quotawindowseconds":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return fmt.Errorf("invalid %s: must be a non-negative integer (0 = unlimited)", normalized)
		}
		setUsageLimitsIntField(&s, normalized, n)
	case "usagelimits.maxcostusd", "usagelimits.projectcostquotausd", "usagelimits.agentcostquotausd":
		amount, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || amount < 0 {
			return fmt.Errorf("invalid %s: must be a non-negative number (0 = unlimited)", normalized)
		}
		setUsageLimitsFloatField(&s, normalized, amount)
	case "deploymentrouting":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			enabled := true
			s.DeploymentRouting = &enabled
		case "0", "false", "no", "off":
			enabled := false
			s.DeploymentRouting = &enabled
		default:
			return fmt.Errorf("deployment_routing must be true or false")
		}
	case "glmthinking", "glmthinkingenabled":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			enabled := true
			s.GLMThinkingEnabled = &enabled
		case "0", "false", "no", "off":
			enabled := false
			s.GLMThinkingEnabled = &enabled
		case "default", "null", "nil", "":
			s.GLMThinkingEnabled = nil
		default:
			return fmt.Errorf("glm_thinking must be true, false, or default")
		}
	case "shipautocommit":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			enabled := true
			s.ShipAutoCommit = &enabled
		case "0", "false", "no", "off":
			enabled := false
			s.ShipAutoCommit = &enabled
		case "default", "null", "nil", "":
			s.ShipAutoCommit = nil
		default:
			return fmt.Errorf("ship_auto_commit must be true, false, or default")
		}
	case "tuimouse":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on", "enable":
			enabled := true
			s.TuiMouse = &enabled
		case "0", "false", "no", "off", "disable":
			enabled := false
			s.TuiMouse = &enabled
		case "default", "null", "nil", "":
			s.TuiMouse = nil
		default:
			return fmt.Errorf("tui_mouse must be true, false, or default")
		}
	case "scrollspeed":
		speed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || speed < 1 || speed > 100 {
			return fmt.Errorf("scroll_speed must be a number between 1 and 100")
		}
		s.ScrollSpeed = speed
	case "scrollmode":
		mode := strings.ToLower(strings.TrimSpace(value))
		switch mode {
		case "auto", "wheel", "trackpad":
			s.ScrollMode = mode
		default:
			return fmt.Errorf("scroll_mode must be auto, wheel, or trackpad")
		}
	case "invertscroll", "invert_scroll":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			s.InvertScroll = true
		case "0", "false", "no", "off":
			s.InvertScroll = false
		default:
			return fmt.Errorf("invert_scroll must be true or false")
		}
	case "compactmode", "compact_mode":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			s.CompactMode = true
		case "0", "false", "no", "off":
			s.CompactMode = false
		default:
			return fmt.Errorf("compact_mode must be true or false")
		}
	case "paginatorlines", "paginator_lines":
		lines, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || lines < 0 {
			return fmt.Errorf("paginator_lines must be a non-negative number")
		}
		s.PaginatorLines = lines
	case "autolint":
		v, err := parseBoolSetting(value)
		if err != nil {
			return fmt.Errorf("auto_lint must be true or false")
		}
		s.AutoLint = &v
	case "autotest":
		v, err := parseBoolSetting(value)
		if err != nil {
			return fmt.Errorf("auto_test must be true or false")
		}
		s.AutoTest = &v
	case "autolinttestmaxrounds":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return fmt.Errorf("auto_lint_test_max_rounds must be a non-negative number")
		}
		s.AutoLintTestMaxRounds = n
	case "autolinttestmaxwallseconds":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return fmt.Errorf("auto_lint_test_max_wall_seconds must be a non-negative number")
		}
		s.AutoLintTestMaxWallSeconds = n
	case "autolinttestmaxfeedbacktokens":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return fmt.Errorf("auto_lint_test_max_feedback_tokens must be a non-negative number")
		}
		s.AutoLintTestMaxFeedbackTokens = n
	case "lintcommand":
		s.LintCommand = splitSettingList(value)
	case "testcommand":
		s.TestCommand = splitSettingList(value)
	case "paginatorshowlinenumbers", "paginator_show_line_nums":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			enabled := true
			s.PaginatorShowLineNums = &enabled
		case "0", "false", "no", "off":
			enabled := false
			s.PaginatorShowLineNums = &enabled
		default:
			return fmt.Errorf("paginator_show_line_nums must be true or false")
		}
	default:
		return fmt.Errorf("unsupported setting key %q", key)
	}
	return SaveGlobal(s)
}

// usageLimitsIntField/FloatField and setters back the usage_limits.*
// setting keys (normalized: underscores stripped, dot retained).
func usageLimitsIntField(c *UsageLimitsConfig, normalized string) int {
	if c == nil {
		return 0
	}
	switch normalized {
	case "usagelimits.maxsteps":
		return c.MaxSteps
	case "usagelimits.maxrequests":
		return c.MaxRequests
	case "usagelimits.tokenbudget":
		return c.TokenBudget
	case "usagelimits.wallclockseconds", "usagelimits.wallclock":
		return c.WallClockSeconds
	case "usagelimits.maxtoolcalls":
		return c.MaxToolCalls
	case "usagelimits.maxturns":
		return c.MaxTurns
	case "usagelimits.projecttokenquota":
		return c.ProjectTokenQuota
	case "usagelimits.agenttokenquota":
		return c.AgentTokenQuota
	case "usagelimits.quotawindowseconds":
		return c.QuotaWindowSeconds
	}
	return 0
}

func usageLimitsFloatField(c *UsageLimitsConfig, normalized string) float64 {
	if c == nil {
		return 0
	}
	switch normalized {
	case "usagelimits.maxcostusd":
		return c.MaxCostUSD
	case "usagelimits.projectcostquotausd":
		return c.ProjectCostQuotaUSD
	case "usagelimits.agentcostquotausd":
		return c.AgentCostQuotaUSD
	}
	return 0
}

func ensureUsageLimitsConfig(s *Settings) *UsageLimitsConfig {
	if s.UsageLimits == nil {
		s.UsageLimits = &UsageLimitsConfig{}
	}
	return s.UsageLimits
}

func setUsageLimitsIntField(s *Settings, normalized string, n int) {
	c := ensureUsageLimitsConfig(s)
	switch normalized {
	case "usagelimits.maxsteps":
		c.MaxSteps = n
	case "usagelimits.maxrequests":
		c.MaxRequests = n
	case "usagelimits.tokenbudget":
		c.TokenBudget = n
	case "usagelimits.wallclockseconds", "usagelimits.wallclock":
		c.WallClockSeconds = n
	case "usagelimits.maxtoolcalls":
		c.MaxToolCalls = n
	case "usagelimits.maxturns":
		c.MaxTurns = n
	case "usagelimits.projecttokenquota":
		c.ProjectTokenQuota = n
	case "usagelimits.agenttokenquota":
		c.AgentTokenQuota = n
	case "usagelimits.quotawindowseconds":
		c.QuotaWindowSeconds = n
	}
}

func setUsageLimitsFloatField(s *Settings, normalized string, amount float64) {
	c := ensureUsageLimitsConfig(s)
	switch normalized {
	case "usagelimits.maxcostusd":
		c.MaxCostUSD = amount
	case "usagelimits.projectcostquotausd":
		c.ProjectCostQuotaUSD = amount
	case "usagelimits.agentcostquotausd":
		c.AgentCostQuotaUSD = amount
	}
}

func normalizeSettingKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "_", "")
	key = strings.ReplaceAll(key, "-", "")
	return key
}

func normalizeProviderName(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	provider = strings.ReplaceAll(provider, "_", "-")
	return provider
}

func apiKeyProviderFromSettingKey(normalized string) (string, bool) {
	for _, prefix := range []string{"apikey.", "apikey:"} {
		if strings.HasPrefix(normalized, prefix) {
			provider := normalizeProviderName(strings.TrimPrefix(normalized, prefix))
			return provider, provider != ""
		}
	}
	return "", false
}

// instructionFormatFromSettingKey extracts the format name from
// "instructionformats.<name>" (normalizeSettingKey keeps the dot). The
// "instruction_formats" spelling normalizes to the same prefix.
func instructionFormatFromSettingKey(normalized string) (string, bool) {
	const prefix = "instructionformats."
	if !strings.HasPrefix(normalized, prefix) {
		return "", false
	}
	format := strings.TrimSpace(strings.TrimPrefix(normalized, prefix))
	if format == "" || !ValidInstructionFormat(format) {
		return "", false
	}
	return strings.ToLower(format), true
}

func parseBoolSettingValue(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", value)
	}
}

func mergeInstructionFormat(m map[string]bool, format string, enabled bool) map[string]bool {
	if m == nil {
		m = make(map[string]bool, 1)
	}
	m[format] = enabled
	return m
}

// parseBoolSetting is the #10 verify-settings spelling; it delegates to
// parseBoolSettingValue (#6) so both call sites share one parser.
func parseBoolSetting(value string) (bool, error) {
	return parseBoolSettingValue(value)
}

func splitSettingList(value string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// BoolPtr returns a pointer to the given bool value.
func BoolPtr(b bool) *bool { return &b }

// ─────────────────────────────────────────────────────────────
// Reflect: API keys from OS secret store only (no .env)
// ─────────────────────────────────────────────────────────────

// ProviderAPIKeyEnv returns the API key env var for a provider (registry first for setup gateways).
func ProviderAPIKeyEnv(provider string) string {
	if env := SetupGatewayCredentialEnv(provider); env != "" {
		return env
	}
	return ""
}

// EnvKeyStatus returns set, empty, or local from the OS credential store.
func EnvKeyStatus(provider string) string {
	engine, err := newRelayEngine()
	if err != nil {
		return "empty"
	}
	status, err := engine.CredentialStatus(context.Background(), provider)
	if err != nil {
		return "empty"
	}
	if status.Configured {
		return "set"
	}
	if strings.TrimSpace(status.EnvVar) == "" {
		return "local"
	}
	return "empty"
}

// AllEnvKeyStatus returns a comma-separated summary of providers with credentials set.
func AllEnvKeyStatus() string {
	var parts []string
	for _, p := range AllCatalogProviders() {
		if EnvKeyStatus(p) == "set" {
			parts = append(parts, p+":set")
		}
	}
	if len(parts) == 0 {
		return "(none set)"
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func providerCredentialEnvAliases(provider string) []string {
	primary := strings.TrimSpace(ProviderAPIKeyEnv(provider))
	seen := map[string]bool{}
	var out []string
	engine, _ := newRelayEngine()
	var aliases []string
	if engine != nil {
		aliases = engine.CredentialEnvKeys(provider)
	}
	for _, env := range aliases {
		env = strings.TrimSpace(env)
		if env == "" || env == primary || seen[env] {
			continue
		}
		seen[env] = true
		out = append(out, env)
	}
	return out
}

// ─────────────────────────────────────────────────────────────
// Live model catalog fetch from relay
// ─────────────────────────────────────────────────────────────

// FetchModelsForProvider returns models from the relay catalog (dynamic; no reflect hardcoded lists).
// RefreshModelCatalogV1 is the explicit network refresh boundary.
func FetchModelsForProvider(provider string) ([]EngineModel, error) {
	provider = gateway.NormalizeProviderID(provider)
	if provider == "" {
		return nil, fmt.Errorf("no provider specified")
	}
	ctx := context.Background()
	models, err := fetchModelsViaRuntime(ctx, provider)
	if err == nil && len(models) > 0 {
		return models, nil
	}
	if refreshErr := TryAutoRefreshCatalog(ctx); refreshErr == nil {
		return fetchModelsViaRuntime(ctx, provider)
	}
	if err != nil {
		return nil, err
	}
	// Custom OpenAI-compatible providers: single model from settings, not reflect catalog data.
	for _, cp := range LoadSettings().CustomProviders {
		if gateway.NormalizeProviderID(cp.Name) != provider {
			continue
		}
		if id := strings.TrimSpace(cp.Model); id != "" {
			return []EngineModel{{
				ID:          id,
				DisplayName: id,
			}}, nil
		}
	}
	return nil, fmt.Errorf("no models found for provider %s in relay catalog (check API keys; reflect will refresh automatically on next start)", provider)
}

// FetchModelsForProviderWithSettings resolves cached models using one
// invocation's effective settings, including its custom gateways.
func FetchModelsForProviderWithSettings(ctx context.Context, settings Settings, provider string) ([]EngineModel, error) {
	provider = gateway.NormalizeProviderID(provider)
	if provider == "" {
		return nil, fmt.Errorf("no provider specified")
	}
	engine, engineErr := NewRelayEngineForSettings(settings)
	if engineErr != nil {
		return nil, engineErr
	}
	models, err := engine.ListModels(ctx, provider, false)
	if err == nil && len(models) > 0 {
		return models, nil
	}
	if refreshed, refreshErr := engine.ListModels(ctx, provider, true); refreshErr == nil && len(refreshed) > 0 {
		return refreshed, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("no models found for provider %s in relay catalog", provider)
}

// ModelsOfSetUpProviders lists the models of all providers that are set up.
// GatewayID is the provider that a model was found at. Providers whose list
// can't be read are left out.
func ModelsOfSetUpProviders(ctx context.Context, settings Settings) ([]EngineModel, error) {
	engine, err := NewRelayEngineForSettings(settings)
	if err != nil {
		return nil, err
	}
	var all []EngineModel
	for _, provider := range engine.Gateways(ctx) {
		if !provider.DeploymentConfigured {
			continue
		}
		models, _ := engine.ListModels(ctx, provider.ID, false)
		for _, m := range models {
			m.GatewayID = provider.ID
			all = append(all, m)
		}
	}
	if len(all) == 0 {
		return nil, errors.New("no provider is set up. Save a key with: reflect login PROVIDER")
	}
	return all, nil
}

func refreshModelCatalog(ctx context.Context, _ bool) (gateway.CatalogSnapshot, error) {
	engine, err := newRelayEngine()
	if err != nil {
		return gateway.CatalogSnapshot{}, err
	}
	return engine.RefreshCatalog(ctx, "")
}

// RefreshModelCatalogV1 asks relay to refresh the remote catalog and provider APIs using env API keys.
func RefreshModelCatalogV1(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	result, err := refreshModelCatalog(ctx, true)
	if err != nil {
		return "", err
	}
	return formatCatalogSnapshot(result), nil
}

// RefreshModelCatalogV1WithSettings refreshes through an invocation-scoped
// engine, so --settings custom gateways participate without global state.
func RefreshModelCatalogV1WithSettings(ctx context.Context, settings Settings) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	engine, err := NewRelayEngineForSettings(settings)
	if err != nil {
		return "", err
	}
	result, err := engine.RefreshCatalog(ctx, "")
	if err != nil {
		return "", err
	}
	return formatCatalogSnapshot(result), nil
}
