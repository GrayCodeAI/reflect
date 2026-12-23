package safety

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	contracts "github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/governance"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/observability/metrics"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/permissions/stableid"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

var reNeedsClarify = regexp.MustCompile(`\[NEEDS CLARIFICATION.*?\]`)

// SpecStage tracks position in the independent spec-driven-development
// workflow. It is orthogonal to AutonomyLevel: a session can be at any
// trust tier while at any spec stage — trust governs *how* a tool call is
// approved, spec stage governs *which* tools are relevant to call right now.
type SpecStage int

const (
	SpecStageNone SpecStage = iota // no active spec workflow
	SpecStageProposal
	SpecStageSpecify
	SpecStageDesign
	SpecStagePlan
	SpecStageTasks
	SpecStageImplementing
)

// PermissionEngine encapsulates all permission-checking logic.
// Extracted from Session to keep the god object lean.
type PermissionEngine struct {
	Memory           *PermissionMemory
	Classifier       *permissions.Classifier
	BypassKill       *permissions.BypassKillswitch
	Autonomy         AutonomyLevel
	AutonomyExplicit bool
	// Revision increments when policy configuration is replaced. It is
	// attached to decisions so audit consumers can correlate evaluations.
	Revision uint64
	Stage    SpecStage
	specDone specDone
	// DryRun is a global kill switch: when true, every tool call is denied
	// unconditionally, regardless of tier or spec stage. Replaces the old
	// PermissionModeDontAsk's hard-lockout role — that mode was otherwise
	// redundant with tier-based asking, but this orthogonal, always-deny
	// behavior (mainly for CI/headless "preview only, never execute" runs)
	// had no equivalent once Mode was removed.
	DryRun bool
	// SpecSlug is the directory name (under .reflect/specs/) for the active
	// spec workflow, set by the Specify tool. Lives here (session-scoped,
	// via PermissionEngine) rather than as a package-level variable in
	// internal/tool, so concurrent sessions/sub-agents in the same process
	// never share or clobber each other's spec directory.
	SpecSlug string

	// Phase gates sequential task completion within the Implementing stage.
	// 0 means no phase gating (default); 1+ means the model should complete
	// Phase N before progressing to N+1.
	Phase    int
	Phases   int                     // total number of phases detected from tasks.md
	PromptFn func(PermissionRequest) // callback to ask user
	// PromptTimeout denies a request nobody answered in time. Zero means
	// five minutes; negative waits for as long as the turn runs.
	PromptTimeout time.Duration
	// ApprovalHook, when non-nil, persists pending-approval records around
	// the prompt (approval-as-data, P1-2) and may honor a previously
	// approved persisted record without re-prompting after revalidation.
	// Nil preserves the historical in-process prompt behavior exactly.
	ApprovalHook ApprovalHookFunc
	// Governance is the POLICY ∩ PROFILE ceiling. It is evaluated before
	// every other gate (hooks, spec stage, rules, autonomy, bypass) so no
	// agent state or user-granted bypass can loosen an administrator-set
	// ceiling. Nil means fail-open (no governance policy installed).
	Governance *governance.Engine
	// Rules is the primary (single consulted) rule store. Legacy stores are
	// read-once-migrated into it by MigrateLegacyRules and then frozen as
	// decision inputs; Memory remains a writable facade mirrored into it.
	Rules *permissions.RememberedRules
	// legacyMigrated records that Memory/UnifiedGrants have been migrated
	// into Rules for this engine lineage.
	legacyMigrated bool
	// migratedExactRules tracks the persisted exact rules currently mirrored
	// into Rules so SyncExactRules can reconcile revocations.
	migratedExactRules []permissions.RememberedRule
	// exactSyncedFor is the exact-rule store instance last synced into
	// Rules; assigning a different store (direct field assignment) triggers
	// a one-time sync on next use.
	exactSyncedFor *permissions.StableRuleStore
	// UnifiedGrants is a legacy precedence-ordered view over session rule
	// stores. Deprecated: migrated into Rules once, then frozen (no longer
	// consulted by the decision path).
	UnifiedGrants *permissions.UnifiedGrants
	// ExactRules is the optional persisted project exact-rule store. Its
	// rules are migrated into Rules (ScopeProject) and reconciled on
	// Remember/Revoke through the permission service; the decision path no
	// longer consults it directly.
	ExactRules *permissions.StableRuleStore
	// Profile is the per-flag autonomy profile consulted by the decision path.
	// When non-nil its NeedsPermission is the single autonomy policy path.
	Profile *AutonomyProfile
	// KnownTools is the registered execution surface. Built-in capability
	// metadata is still required for rich policy decisions, but registered
	// custom tools are legitimate and must not be mistaken for unregistered
	// tools merely because they have no static policy entry.
	KnownTools map[string]struct{}
	// UntrustedTools are registered external tools (currently MCP). They may
	// execute after an explicit remembered rule or user approval, but registry
	// membership and autonomy never implicitly authorize them.
	UntrustedTools map[string]struct{}
	// neverAllow is the personal hard-ceiling rule set (deny rules that even
	// YOLO + bypass cannot override). Parsed from settings.NeverAllow.
	neverAllow []string
	// neverAllowMu guards neverAllow; set via SetNeverAllow under the engine's
	// existing mutation points.
	neverAllowMu sync.RWMutex
	// specAllowTests enables safe test commands during the spec workflow.
	specAllowTests bool
	// Metrics records every decision for telemetry. Nil means no telemetry.
	Metrics *metrics.PermissionMetrics
	// auditLog is the in-memory ring buffer of recent decisions surfaced via
	// /autonomy audit. Nil disables the audit trail.
	auditLog *permissionAuditLog
	// ClassifierAuto enables the env-gated classifier auto-approve stage
	// (P1-1). Default false: deterministic classifiers and the prompt path
	// behave exactly as before. The host sets this only when settings and
	// REFLECT_CLASSIFIER_AUTO=1 both enable it and wires AutoClassifier.
	ClassifierAuto bool
	// AutoClassifier is the Relay-backed seam consulted by the classifier
	// stage. Nil with ClassifierAuto set degrades to the prompt path
	// interactively and denies unattended (fail-closed).
	AutoClassifier AutoClassifier
	// ClassifierAllowDangerous lists explicit rule specs (Tool(pattern))
	// that may be classifier-approved despite matching a dangerous pattern.
	// The classifier alone can never approve a dangerous call.
	ClassifierAllowDangerous []string
	// ClassifierTimeout bounds one seam consultation; zero uses
	// DefaultClassifierTimeout.
	ClassifierTimeout time.Duration
	// Unattended marks cron/CI/daemon/exec contexts set by the host. When
	// true and the classifier is unavailable, calls deny instead of prompting.
	Unattended bool
	// OnClassifierDecision, when non-nil, receives every classifier-stage
	// audit entry beside the in-memory classifierAudit ring, so hosts can
	// persist decisions (e.g. to the security log) without the policy core
	// depending on storage. Nil preserves ring-only behaviour. Decisions
	// only exist while ClassifierAuto is enabled, so the hook never fires
	// (and writes nothing) in disabled or preview modes.
	OnClassifierDecision ClassifierDecisionHookFunc
	// classifierGuard and classifierAudit are shared across clones like
	// Metrics/auditLog. Nil on struct-literal engines disables the guard
	// and audit trail (verdicts stay fail-closed).
	classifierGuard *classifierLoopGuard
	classifierAudit *classifierAuditLog
}

// DecisionOutcome is the result of evaluating a tool request.
type DecisionOutcome string

const (
	DecisionAllow DecisionOutcome = "allow"
	DecisionAsk   DecisionOutcome = "ask"
	DecisionDeny  DecisionOutcome = "deny"
)

// DecisionReason is stable metadata for callers, telemetry, and tests. The
// human-readable message remains available through Decision.Message.
type DecisionReason string

const (
	ReasonDryRun            DecisionReason = "dry_run"
	ReasonHookDenied        DecisionReason = "hook_denied"
	ReasonSpecGate          DecisionReason = "spec_gate"
	ReasonRuleDenied        DecisionReason = "rule_denied"
	ReasonRuleAllowed       DecisionReason = "rule_allowed"
	ReasonGrantAllowed      DecisionReason = "grant_allowed"
	ReasonGrantDenied       DecisionReason = "grant_denied"
	ReasonAutonomy          DecisionReason = "autonomy"
	ReasonBypass            DecisionReason = "bypass"
	ReasonUserPrompt        DecisionReason = "user_prompt"
	ReasonPromptUnavailable DecisionReason = "prompt_unavailable"
	ReasonGovernance        DecisionReason = "governance"
)

// Decision is the structured result of a permission evaluation.
type Decision struct {
	Outcome DecisionOutcome
	Reason  DecisionReason
	Message string
	// Approved is true if a person has seen this very call and allowed it,
	// now or with an "always" for the same call.
	Approved     bool
	Capabilities []Capability
	Risk         RiskLevel
	Revision     uint64
}

// PolicySnapshot captures the scalar policy state for one tool evaluation.
// Callers can use it to ensure a request is evaluated consistently even when
// the live session settings change while the tool is running.
type PolicySnapshot struct {
	Autonomy         AutonomyLevel
	AutonomyExplicit bool
	Stage            SpecStage
	DryRun           bool
	SpecSlug         string
	// SpecDone is the serialized completion bitmask for the parallel
	// Specify/Design stages. It is intentionally an int at the snapshot
	// boundary because the bitmask type is private to this package.
	SpecDone       int
	SpecAllowTests bool
	Phase          int
	Phases         int
	Revision       uint64
	Rules          RuleSnapshot
	// ExactRules is the shared project-level exact-rule store. It is
	// internally synchronized and must remain attached to child sessions.
	ExactRules *permissions.StableRuleStore
	// NeverAllow is the user's hard permission ceiling. It must travel with
	// snapshots so child sessions and cross-goroutine evaluations cannot lose
	// a deny rule that autonomy and bypass are forbidden to override.
	NeverAllow  []string
	AllowedDirs []string
	// ClassifierAuto carries the P1-1 scalar policy (enabled flag,
	// dangerous allowlist, unattended marker) to child sessions. The seam,
	// loop guard, audit log, and OnClassifierDecision hook are shared
	// services (like Classifier and Metrics) and travel via clone(), not
	// the snapshot.
	ClassifierAuto           bool
	ClassifierAllowDangerous []string
	Unattended               bool
}

// Snapshot returns a copy of the engine's request-relevant scalar policy.
func (pe *PermissionEngine) Snapshot() PolicySnapshot {
	var rules RuleSnapshot
	if pe.Memory != nil {
		rules = pe.Memory.Snapshot()
	}
	return PolicySnapshot{
		Autonomy: pe.Autonomy, AutonomyExplicit: pe.AutonomyExplicit,
		Stage: pe.Stage, DryRun: pe.DryRun,
		SpecSlug: pe.SpecSlug, SpecDone: int(pe.specDone), SpecAllowTests: pe.specAllowTests,
		Phase: pe.Phase, Phases: pe.Phases, Revision: pe.Revision,
		Rules: rules, ExactRules: pe.ExactRules, NeverAllow: pe.NeverAllow(),
		ClassifierAuto:           pe.ClassifierAuto,
		ClassifierAllowDangerous: append([]string(nil), pe.ClassifierAllowDangerous...),
		Unattended:               pe.Unattended,
	}
}

// Copy returns an evaluation copy safe to construct without copying the
// engine's mutex. Concurrency-safe services (Memory, UnifiedGrants,
// Governance, Classifier, BypassKill, Metrics, and Profile) remain shared;
// scalar policy fields and the never-allow slice are copied. PromptFn is
// preserved.
func (pe *PermissionEngine) Copy() *PermissionEngine {
	if pe == nil {
		return nil
	}
	return pe.clone()
}

// clone copies the evaluation configuration without copying the mutex. The
// engine is intentionally composed of scalar policy state plus shared,
// concurrency-safe services; keeping this in one place prevents Copy,
// snapshot evaluation, and preview evaluation from drifting apart as new
// policy fields are added.
func (pe *PermissionEngine) clone() *PermissionEngine {
	if pe == nil {
		return nil
	}
	return &PermissionEngine{
		Autonomy:                 pe.Autonomy,
		AutonomyExplicit:         pe.AutonomyExplicit,
		Stage:                    pe.Stage,
		DryRun:                   pe.DryRun,
		SpecSlug:                 pe.SpecSlug,
		specDone:                 pe.specDone,
		Phase:                    pe.Phase,
		Phases:                   pe.Phases,
		Revision:                 pe.Revision,
		Memory:                   pe.Memory,
		ExactRules:               pe.ExactRules,
		UnifiedGrants:            pe.UnifiedGrants,
		Rules:                    pe.Rules,
		legacyMigrated:           pe.legacyMigrated,
		migratedExactRules:       append([]permissions.RememberedRule(nil), pe.migratedExactRules...),
		exactSyncedFor:           pe.exactSyncedFor,
		Profile:                  pe.Profile,
		KnownTools:               pe.KnownTools,
		UntrustedTools:           pe.UntrustedTools,
		Governance:               pe.Governance,
		Classifier:               pe.Classifier,
		BypassKill:               pe.BypassKill,
		PromptFn:                 pe.PromptFn,
		PromptTimeout:            pe.PromptTimeout,
		ApprovalHook:             pe.ApprovalHook,
		Metrics:                  pe.Metrics,
		auditLog:                 pe.auditLog,
		specAllowTests:           pe.specAllowTests,
		neverAllow:               pe.NeverAllow(),
		ClassifierAuto:           pe.ClassifierAuto,
		AutoClassifier:           pe.AutoClassifier,
		ClassifierAllowDangerous: append([]string(nil), pe.ClassifierAllowDangerous...),
		ClassifierTimeout:        pe.ClassifierTimeout,
		Unattended:               pe.Unattended,
		OnClassifierDecision:     pe.OnClassifierDecision,
		classifierGuard:          pe.classifierGuard,
		classifierAudit:          pe.classifierAudit,
	}
}

// NewPermissionEngine creates a PermissionEngine with sensible defaults.
func NewPermissionEngine() *PermissionEngine {
	pe := &PermissionEngine{
		Memory:     NewPermissionMemory(),
		Classifier: permissions.NewClassifier(),
		BypassKill: permissions.NewBypassKillswitch(),
		Governance: governance.New(),
	}
	pe.UnifiedGrants = permissions.NewUnifiedGrants(pe.Memory)
	// Primary rule store: migrate the legacy stores read-once into Rules
	// (which then is the only store the decision path consults) and attach
	// the Memory write-through mirror.
	pe.Rules = permissions.NewRememberedRules()
	pe.MigrateLegacyRules()
	pe.Metrics = metrics.NewPermissionMetrics()
	pe.auditLog = newPermissionAuditLog(256)
	pe.classifierGuard = &classifierLoopGuard{}
	pe.classifierAudit = newClassifierAuditLog(256)
	pe.Profile = ProfileFromLevel(pe.Autonomy)
	return pe
}

// CheckTool determines if a tool call is allowed, denied, or needs user prompt.
// Returns (granted bool, denyReason string).
// If the user must be asked, it blocks on PromptFn for up to PromptTimeout.
//
// Decision order (P0-1): DryRun → governance ceiling → never-allow →
// PreToolUse hooks → spec workflow guard (workflow layer) → destructive
// hard floor → single primary rule store → untrusted/unknown prompt →
// autonomy mode + classifiers → bypass → user prompt. Governance stays
// first among the policy gates so no hook or bypass can loosen the
// administrator ceiling (hooks can only deny, never grant).
func (pe *PermissionEngine) CheckTool(ctx context.Context, tc ToolCallInfo) (bool, string) {
	d := pe.CheckToolDecision(ctx, tc)
	return d.Outcome == DecisionAllow, d.Message
}

// CheckToolSnapshot evaluates a request using the supplied immutable scalar
// policy snapshot. Mutable rule stores and the prompt callback remain owned by
// the engine so remembered decisions and user approval keep their semantics.
func (pe *PermissionEngine) CheckToolSnapshot(ctx context.Context, tc ToolCallInfo, snapshot PolicySnapshot) Decision {
	// Spec-stage gate (proposal C): consulted for preview accuracy.
	if d, handled := pe.SpecStageDecision(ctx, tc, canonicalToolName(tc.Name)); handled {
		return pe.decorateDecision(tc, d, true)
	}
	// Build a fresh engine from the snapshot instead of copying *pe. Copying
	// would clone the sync.RWMutex; clone copies only the non-locking
	// configuration and the snapshot then replaces the mutable policy inputs.
	clone := pe.clone()
	clone.Autonomy = snapshot.Autonomy
	clone.AutonomyExplicit = snapshot.AutonomyExplicit
	clone.Stage = snapshot.Stage
	clone.DryRun = snapshot.DryRun
	clone.SpecSlug = snapshot.SpecSlug
	clone.specDone = specDone(snapshot.SpecDone)
	clone.specAllowTests = snapshot.SpecAllowTests
	clone.Phase = snapshot.Phase
	clone.Phases = snapshot.Phases
	clone.Revision = snapshot.Revision
	clone.Memory = NewPermissionMemoryFromSnapshot(snapshot.Rules)
	clone.neverAllow = append([]string(nil), snapshot.NeverAllow...)
	clone.ClassifierAuto = snapshot.ClassifierAuto
	clone.ClassifierAllowDangerous = append([]string(nil), snapshot.ClassifierAllowDangerous...)
	clone.Unattended = snapshot.Unattended
	clone.ExactRules = snapshot.ExactRules
	// The snapshot carries its own session-rule state, so the clone gets a
	// fresh primary store migrated from the snapshot (never the live
	// engine's Rules, which may differ after the snapshot was taken).
	clone.Rules = permissions.NewRememberedRules()
	clone.legacyMigrated = false
	clone.migratedExactRules = nil
	clone.exactSyncedFor = nil
	if clone.UnifiedGrants != nil {
		clone.UnifiedGrants = permissions.NewUnifiedGrants(clone.Memory)
	}
	clone.MigrateLegacyRules()
	return clone.CheckToolDecision(ctx, tc)
}

// CheckToolDecision returns structured policy metadata while preserving the
// existing permission behavior and human-readable messages.
func (pe *PermissionEngine) CheckToolDecision(ctx context.Context, tc ToolCallInfo) Decision {
	d := pe.evaluateToolDecision(ctx, tc, true)
	return pe.decorateDecision(tc, d, true)
}

func (pe *PermissionEngine) decorateDecision(tc ToolCallInfo, d Decision, record bool) Decision {
	policy := ToolPolicyFor(tc.Name)
	d.Capabilities = policy.Capabilities
	d.Risk = ActionRisk(tc.Name, tc.Args)
	d.Revision = pe.Revision
	// Record telemetry + audit trail only for an execution check. Preview
	// evaluation must remain observational; otherwise a caller that renders a
	// policy preview changes the audit history and decision counters.
	if record && pe.Metrics != nil {
		outcome := string(d.Outcome)
		pe.Metrics.RecordDecision(outcome, string(d.Reason))
	}
	if record && pe.auditLog != nil {
		pe.auditLog.record(tc.Name, ToolSummary(tc.Name, tc.Args), d.Outcome, d.Reason)
	}
	return d
}

// EvaluateTool performs policy evaluation without waiting for UI approval.
// It returns DecisionAsk when the only remaining step is user approval.
// CheckToolDecision remains the compatibility API that performs the prompt.
func (pe *PermissionEngine) EvaluateTool(ctx context.Context, tc ToolCallInfo) Decision {
	// Spec-stage gate (proposal C): consulted for preview accuracy.
	if d, handled := pe.SpecStageDecision(ctx, tc, canonicalToolName(tc.Name)); handled {
		return pe.decorateDecision(tc, d, false)
	}
	// Build a fresh engine with PromptFn nil (so it returns Ask instead of
	// blocking). We avoid copying *pe to dodge the vet copylocks warning from
	// the embedded sync.RWMutex.
	clone := pe.clone()
	clone.PromptFn = nil
	d := clone.evaluateToolDecision(ctx, tc, false)
	d = clone.decorateDecision(tc, d, false)
	if d.Reason == ReasonPromptUnavailable {
		d.Outcome = DecisionAsk
		d.Reason = ReasonUserPrompt
		d.Message = "Permission approval required."
	}
	return d
}

func (pe *PermissionEngine) evaluateToolDecision(ctx context.Context, tc ToolCallInfo, recordTelemetry bool) Decision {
	// Collapse any legacy intermediate level onto the canonical modes
	// before policy evaluation (stricter-or-equal migration).
	pe.Autonomy = NormalizeAutonomyLevel(pe.Autonomy)
	if pe.DryRun {
		return Decision{Outcome: DecisionDeny, Reason: ReasonDryRun, Message: "dry-run: tool execution disabled"}
	}

	// Governance ceiling — evaluated first so no later gate (hooks, spec
	// stage, remembered rules, autonomy, bypass kill-switch) can override an
	// administrator-set POLICY ∩ PROFILE decision. This is the un-disableable
	// org ceiling: deny in either layer denies regardless of what the agent
	// or user grants at lower layers.
	if pe.Governance != nil {
		if d := pe.GovernanceDecision(tc); !d.Allowed {
			if recordTelemetry && pe.Metrics != nil {
				pe.Metrics.RecordGovernanceDenial(tc.Name)
			}
			return Decision{Outcome: DecisionDeny, Reason: ReasonGovernance, Message: d.Reason}
		}
	}

	// Personal hard ceiling — evaluated before hooks and spec workflow gates.
	// A never-rule is the user's unconditional deny and must not be bypassed by
	// a workflow allow, autonomy tier, remembered grant, or break-glass switch.
	if denied, spec := pe.checkNeverAllow(tc); denied {
		return Decision{Outcome: DecisionDeny, Reason: ReasonRuleDenied, Message: "denied by personal ceiling: " + spec}
	}

	toolName := canonicalToolName(tc.Name)

	// PreToolUse decision hooks — deny gate before autonomy. Hooks that
	// return allow/nil do not grant permission by themselves; they only
	// short-circuit when ActionDeny (or equivalent).
	if denied, reason := pe.checkPreToolHooks(tc); denied {
		return Decision{Outcome: DecisionDeny, Reason: ReasonHookDenied, Message: reason}
	}

	// Workflow-layer spec guard (see workflow_guard.go): invoked by the
	// engine as a named step, and also enforced by the tool execution layer
	// before the permission check (defense in depth).
	if d, handled := pe.workflowGuard().Evaluate(ctx, tc, toolName); handled {
		return d
	}

	summary := ToolSummary(tc.Name, tc.Args)

	// Destructive commands are hard-blocked regardless of autonomy, rule
	// memory, or the bypass kill-switch (H6). The tool layer independently
	// rejects them (IsDestructiveCommand in BashTool.Execute), but failing
	// closed here too keeps the policy engine authoritative and prevents the
	// bypass from even appearing to grant destructive commands. Placed before
	// the rule/auto/autonomy allow paths so nothing can override it.
	// Sole exception (P1-1): with classifier auto explicitly enabled AND an
	// explicit classifier_auto_allow_dangerous match, the deny is deferred
	// to the classifier stage — remember/allow rules and bypass still
	// cannot shortcut it, and the classifier must also approve.
	classifierDangerousDeferred := false
	if toolName == "Bash" || toolName == "PowerShell" {
		if cmd, ok := tc.Args["command"].(string); ok && (tool.IsDestructiveCommand(cmd) || (toolName == "PowerShell" && tool.IsPowerShellDestructive(cmd))) {
			if pe.ClassifierAuto && pe.classifierDangerousAllowed(toolName, cmd) {
				classifierDangerousDeferred = true
			} else {
				return Decision{Outcome: DecisionDeny, Reason: ReasonRuleDenied, Message: "denied: destructive command is blocked even with bypass/autonomy enabled"}
			}
		}
	}

	// Explicit remembered decisions are policy rules, consulted from the
	// single primary rule store (legacy Memory/UnifiedGrants/persisted
	// exact rules were migrated into it read-once and frozen). They are
	// checked before autonomy can short-circuit the request, especially
	// for deny rules; inside the store, deny wins over allow.
	// Persisted exact rules were migrated into this store by #1, so the
	// classifier-dangerous deferral below applies to them as well.
	if allowed, found, msg := pe.lookupRememberedRule(tc); found {
		if allowed {
			if !classifierDangerousDeferred {
				return Decision{Outcome: DecisionAllow, Reason: ReasonGrantAllowed, Message: msg, Approved: pe.approvedAlways(tc)}
			}
			// Deferred dangerous: fall through to the classifier stage.
		} else {
			return Decision{Outcome: DecisionDeny, Reason: ReasonGrantDenied, Message: msg}
		}
	}
	// External tools do not get implicit trust from being registered. An
	// explicit remembered rule above is still honored; otherwise they follow
	// the normal approval path even under YOLO or bypass mode.
	if pe.isUntrustedTool(tc.Name) {
		return pe.promptDecision(ctx, tc)
	}
	// Unknown/custom tools have no trusted capability declaration. Never let
	// autonomy or the bypass switch turn an unregistered tool into an implicit
	// allow; an explicit remembered rule may authorize it above, otherwise it
	// must go through the human approval path (or fail closed headlessly).
	if !pe.isRegisteredOrPolicyKnown(tc.Name) {
		return pe.promptDecision(ctx, tc)
	}

	// Keep the profile's level in sync with the engine's current Autonomy so
	// direct field assignments (e.g. in tests or legacy callers) take effect.
	if pe.Profile != nil && pe.Profile.Level != pe.Autonomy {
		overrides := pe.Profile.Overrides()
		pe.Profile = ProfileFromLevel(pe.Autonomy)
		// Re-apply user overrides after deriving the new tier defaults. A tier
		// change must not silently erase explicit per-flag policy.
		pe.Profile.ApplyOverrides(overrides)
	}

	isSafe := !ToolNeedsPermission(tc.Name, tc.Args)
	identity := ToolIdentity(tc.Name, tc.Args)
	// The shell fast path is allowlisted, not merely “not suspicious”. This
	// keeps unknown Bash syntax and all PowerShell syntax out of unattended
	// execution while preserving the low-friction path for common read-only
	// commands at the Full tier.
	if toolName == "Bash" {
		// Judge the complete command; the summary is cut off for display.
		isSafe = pe.Classifier != nil && pe.Classifier.Classify(identity) == "safe"
	} else if toolName == "PowerShell" {
		isSafe = false
	} else if isWriteTool(toolName) {
		// File-write classifier (proposal E): a write is "safe" only when it
		// stays inside the project and avoids sensitive/secret files. Unsafe
		// writes prompt even at the auto-safe tier.
		if path, ok := pathArgument(tc.Args); ok {
			isSafe = isSafeFileWrite(tc.WorkingDir, path)
		} else {
			isSafe = false
		}
	} else if path := savedFile(toolName, tc.Args); path != "" {
		isSafe = isSafeFileWrite(tc.WorkingDir, path)
	}
	// When a Profile is active (always, after NewPermissionEngine) it consults
	// The profile is normally initialized by NewPermissionEngine. Construct a
	// local default only for lightweight callers that build the engine directly.
	profile := pe.Profile
	if profile == nil {
		profile = ProfileFromLevel(pe.Autonomy)
	}
	// Classifier auto-approve stage (P1-1, integration order): after the
	// single remembered-rule store and before mode/profile and bypass
	// shortcuts, so an enabled classifier can fail-closed on dangerous
	// patterns that a mode shortcut would otherwise allow. Only on
	// execution checks (never previews); falls through when disabled,
	// when the seam is unavailable interactively, or when the loop guard
	// has tripped interactively.
	if d, handled := pe.classifierDecision(ctx, tc, summary, pe.classifierDeterministicLabel(toolName, identity, isSafe), classifierDangerousDeferred || pe.isClassifierDangerous(toolName, tc, summary), recordTelemetry); handled {
		return d
	}
	if !profile.NeedsPermission(tc.Name, isSafe) && !classifierDangerousDeferred {
		return Decision{Outcome: DecisionAllow, Reason: ReasonAutonomy}
	}
	if pe.BypassKill != nil && pe.BypassKill.IsEnabled() && !classifierDangerousDeferred {
		// Audit bypass usage so there is a record of every tool call the
		// kill-switch approved (H6). Note the destructive-command hard-deny
		// above still applies: bypass cannot grant destructive commands.
		now := time.Now()
		grant := pe.BypassKill.Grant()
		scope := "all"
		if grant != nil {
			// Time-bound bypass: auto-expire.
			if grant.IsExpired(now) {
				if recordTelemetry {
					pe.BypassKill.Disable()
				}
				return pe.promptDecision(ctx, tc)
			}
			// Scoped bypass: only cover matching categories.
			cat := permissions.ToolCategory(tc.Name)
			if !grant.Covers(cat) {
				return pe.promptDecision(ctx, tc)
			}
			if len(grant.Scope) > 0 {
				scope = strings.Join(grant.Scope, ",")
			}
		}
		if recordTelemetry {
			slog.Warn("permission bypass used", "tool", tc.Name, "summary", summary, "scope", scope)
		}
		if recordTelemetry && pe.Metrics != nil {
			pe.Metrics.RecordBypass(scope)
		}
		return Decision{Outcome: DecisionAllow, Reason: ReasonBypass, Message: "bypass: permission checks bypassed"}
	}
	return pe.promptDecision(ctx, tc)
}

func (pe *PermissionEngine) isUntrustedTool(name string) bool {
	if pe == nil || pe.UntrustedTools == nil {
		return false
	}
	if _, ok := pe.UntrustedTools[strings.TrimSpace(name)]; ok {
		return true
	}
	_, ok := pe.UntrustedTools[canonicalToolName(name)]
	return ok
}

func (pe *PermissionEngine) isRegisteredOrPolicyKnown(name string) bool {
	if isKnownTool(name) {
		return true
	}
	if pe == nil || pe.KnownTools == nil {
		return false
	}
	if _, ok := pe.KnownTools[canonicalToolName(name)]; ok {
		return true
	}
	_, ok := pe.KnownTools[strings.TrimSpace(name)]
	return ok
}

// ensurePrimaryRuleStore lazily migrates the legacy rule stores into the
// primary store exactly once for this engine lineage, and (re)attaches the
// PermissionMemory write-through mirror. Engines built as struct literals
// (Rules nil, legacyMigrated false) migrate on first use; engines from
// NewPermissionEngine are already migrated.
func (pe *PermissionEngine) ensurePrimaryRuleStore() {
	if pe.Rules == nil {
		pe.Rules = permissions.NewRememberedRules()
	}
	if pe.Memory != nil {
		pe.Memory.AttachMirror(pe.Rules)
	}
	if !pe.legacyMigrated {
		if pe.Memory != nil {
			for _, g := range pe.Memory.Grants() {
				pe.Rules.Add(permissions.RememberedRuleFromGrant(g, permissions.ScopeSession))
			}
		}
		if pe.UnifiedGrants != nil {
			for _, g := range pe.UnifiedGrants.All(time.Now()) {
				pe.Rules.Add(permissions.RememberedRuleFromGrant(g, permissions.ScopeSession))
			}
		}
		pe.legacyMigrated = true
	}
	// A newly assigned exact-rule store (direct field assignment, as in
	// inspection and tests) is synced read-once on first use after the
	// assignment; after that it is reconciled only at service mutation
	// points via MigrateLegacyRules.
	if pe.ExactRules != pe.exactSyncedFor {
		pe.syncExactRules()
	}
}

// MigrateLegacyRules migrates the legacy rule stores (PermissionMemory,
// UnifiedGrants, persisted exact rules) into the primary Rules store and
// freezes them as decision inputs: after migration the decision path
// consults only Rules. Session-rule writes through PermissionMemory keep
// flowing into Rules via the mirror, and persisted exact rules are
// reconciled (adds on Remember, removes on Revoke) on every call, so
// service mutation points call this after changing any legacy store.
// It is idempotent: RememberedRules.Add dedupes identical rules.
func (pe *PermissionEngine) MigrateLegacyRules() {
	if pe == nil {
		return
	}
	pe.ensurePrimaryRuleStore()
	pe.syncExactRules()
}

// ResetRuleMigration forgets that legacy stores were migrated. Call it
// after replacing Memory or Rules wholesale (snapshot installs, SetMemory)
// before calling MigrateLegacyRules, so the new contents are migrated.
func (pe *PermissionEngine) ResetRuleMigration() {
	if pe == nil {
		return
	}
	pe.legacyMigrated = false
	pe.migratedExactRules = nil
	pe.exactSyncedFor = nil
	if pe.Memory != nil && pe.Rules != nil {
		pe.Memory.AttachMirror(pe.Rules)
	}
}

// syncExactRules reconciles the persisted exact-rule store into the primary
// store: newly remembered rules are added, revoked rules are removed.
func (pe *PermissionEngine) syncExactRules() {
	if pe.Rules == nil {
		pe.Rules = permissions.NewRememberedRules()
	}
	current := migratedExactRulesFromStore(pe.ExactRules)
	// Reconcile against the migrated rules actually present in the shared
	// primary store (ScopeProject marks them), not only this
	// engine copy's tracking slice: evaluation clones share Rules but
	// discard their tracking after syncing, so clone-added rules must
	// still be removable here when they are later revoked.
	for _, existing := range pe.Rules.Rules() {
		if existing.Scope == permissions.ScopeProject && !containsRuleTuple(current, existing) {
			pe.Rules.RemoveRule(existing)
		}
	}
	for _, rule := range current {
		pe.Rules.Add(rule)
	}
	pe.migratedExactRules = current
	pe.exactSyncedFor = pe.ExactRules
}

func containsRuleTuple(rules []permissions.RememberedRule, want permissions.RememberedRule) bool {
	for _, r := range rules {
		if r.Tool == want.Tool && r.Identity == want.Identity && r.Pattern == want.Pattern &&
			r.Exact == want.Exact && r.Allow == want.Allow && r.Source == want.Source &&
			r.Expires.Equal(want.Expires) {
			return true
		}
	}
	return false
}

// migratedExactRulesFromStore converts persisted stable-id exact rules to
// primary-store rules. The stableid kind does not encode a tool name (a
// command rule may be Bash or PowerShell, a file-mutation rule Write or
// Edit), so the migrated rule uses tool "*" with the exact identity still
// required — this preserves the legacy resolution behavior (including the
// pre-prefix canonical form, whose whole canonical string is the identity).
// A structured-tool rule that is only the name of a tool is for all its calls.
func migratedExactRulesFromStore(store *permissions.StableRuleStore) []permissions.RememberedRule {
	if store == nil {
		return nil
	}
	var out []permissions.RememberedRule
	for _, snap := range store.List() {
		identity := snap.Key.Canonical
		if i := strings.IndexByte(identity, 0); i >= 0 {
			identity = identity[i+1:]
		}
		source := permissions.SourceUserDeny
		if snap.Decision == stableid.Allow {
			source = permissions.SourceUserAllow
		}
		rule := permissions.RememberedRule{
			Tool: "*", Identity: identity, Pattern: identity, Exact: true,
			Allow: snap.Decision == stableid.Allow, Source: source,
			Scope: permissions.ScopeProject, Label: "persisted exact rule",
		}
		out = append(out, rule)
		if snap.Key.Kind == stableid.KindStructuredTool && !strings.Contains(identity, " ") {
			rule.Tool, rule.Identity, rule.Pattern, rule.Exact = canonicalToolName(identity), "", "*", false
			out = append(out, rule)
		}
	}
	return out
}

// lookupRememberedRule consults the single primary rule store. Post-
// migration this is the ONLY rule store the decision path reads: legacy
// stores were migrated read-once (see MigrateLegacyRules) and are frozen —
// Memory writes reach the primary store only through its mirror.
func (pe *PermissionEngine) lookupRememberedRule(tc ToolCallInfo) (bool, bool, string) {
	pe.ensurePrimaryRuleStore()
	real, other := ruleNames(tc)
	allowed := false
	for i, name := range slices.Concat(real, other) {
		ok, found := pe.Rules.Check(name.tool, name.text, name.identity, time.Now())
		if found && !ok {
			return false, true, "Permission denied (rule)."
		}
		allowed = allowed || ok && i < len(real)
	}
	if files := changedFiles(tc); len(files) > 0 {
		for _, rule := range pe.Rules.Rules() {
			if !rule.Allow && rule.Active(time.Now()) && changesFile(rule.Tool, rule.Pattern) &&
				slices.ContainsFunc(files, func(file string) bool { return permissions.DenyRuleMatches(rule.Tool, rule.Pattern, file) }) {
				return false, true, "Permission denied (rule)."
			}
		}
	}
	if allowed {
		return true, true, "Permission allowed by remembered rule."
	}
	return false, false, ""
}

// approvedAlways reports whether a rule for exactly this call allows it.
func (pe *PermissionEngine) approvedAlways(tc ToolCallInfo) bool {
	name, identity := canonicalToolName(tc.Name), ToolIdentity(tc.Name, tc.Args)
	return slices.ContainsFunc(pe.Rules.Rules(), func(rule permissions.RememberedRule) bool {
		return rule.Exact && rule.Allow && rule.Active(time.Now()) && rule.Tool == name && rule.Identity == identity
	})
}

// SetNeverAllow replaces the personal hard-ceiling rule set. Each spec has the
// same format as PermissionMemory.AllowSpec: "Bash(rm -rf *)", "Write(*.env)",
// or "Delete" (tool-wide).
func (pe *PermissionEngine) SetNeverAllow(specs []string) {
	pe.neverAllowMu.Lock()
	defer pe.neverAllowMu.Unlock()
	pe.neverAllow = append([]string(nil), specs...)
}

// NeverAllow returns a copy of the current never-allow rules.
func (pe *PermissionEngine) NeverAllow() []string {
	pe.neverAllowMu.RLock()
	defer pe.neverAllowMu.RUnlock()
	return append([]string(nil), pe.neverAllow...)
}

// checkNeverAllow reports whether a tool call matches a never-rule. Returns
// (denied, matchedSpec).
func (pe *PermissionEngine) checkNeverAllow(tc ToolCallInfo) (bool, string) {
	pe.neverAllowMu.RLock()
	rules := pe.neverAllow
	pe.neverAllowMu.RUnlock()
	if len(rules) == 0 {
		return false, ""
	}

	for _, name := range slices.Concat(ruleNames(tc)) {
		for _, spec := range rules {
			tool, pattern := parseRuleSpec(spec)
			if tool != "*" && canonicalToolName(tool) != name.tool {
				continue
			}
			// Empty pattern means tool-wide (e.g. "Delete" blocks all Delete calls).
			if pattern == "" || permissions.DenyRuleMatches(name.tool, normalizeRulePattern(pattern), name.text) {
				return true, spec
			}
		}
	}
	for _, file := range changedFiles(tc) {
		for _, spec := range rules {
			tool, pattern := parseRuleSpec(spec)
			if tool = canonicalToolName(tool); changesFile(tool, pattern) && permissions.DenyRuleMatches(tool, pattern, file) {
				return true, spec
			}
		}
	}
	return false, ""
}

// GovernanceDecision holds a call only against the administrator's policy.
func (pe *PermissionEngine) GovernanceDecision(tc ToolCallInfo) governance.Decision {
	if !pe.Governance.Configured() {
		return pe.Governance.Evaluate(tc.Name) // also denies if the policy is broken
	}
	if files := pe.Governance.EvaluateFiles(namedFiles(tc)...); !files.Allowed {
		return files
	}
	line, shell := shellLine(tc)
	if !shell {
		// Patterns know a call by its file, the name of its tool, its address or
		// all its arguments. As for other rules, a file behind a link is only
		// allowed by its real name.
		real, other := ruleNames(tc)
		texts := []string{canonicalToolName(tc.Name)}
		for _, name := range real {
			texts = append(texts, name.text)
		}
		if url, _ := tc.Args["url"].(string); url != "" {
			texts = append(texts, url)
		}
		decision := pe.Governance.Evaluate(tc.Name, texts...)
		for _, name := range other {
			if d := pe.Governance.Evaluate(tc.Name, name.text); decision.Allowed && !d.Allowed && d.Rule != "not_governed" {
				return d
			}
		}
		return decision
	}
	// A shell line is as good as the worst command it runs.
	forms := permissions.CommandForms("Bash", line)
	if canonicalToolName(tc.Name) == "PowerShell" {
		forms = permissions.CommandForms("PowerShell", line)
	}
	decision := pe.Governance.Evaluate(tc.Name, forms[0])
	for _, form := range forms[1:] {
		d := pe.Governance.Evaluate(tc.Name, form)
		if decision.Allowed && !d.Allowed && (d.Rule != "not_governed" || !permissions.HarmlessCommand(form)) {
			return d
		}
	}
	return decision
}

// SetSpecAllowTests enables or disables safe test commands during the spec
// workflow.
func (pe *PermissionEngine) SetSpecAllowTests(allow bool) {
	pe.specAllowTests = allow
}

// AuditLog returns the engine's audit log, or nil if disabled.
func (pe *PermissionEngine) AuditLog() *permissionAuditLog {
	return pe.auditLog
}

// ClassifierAuditLog returns the engine's classifier audit log, or nil if
// disabled. Mirrors AuditLog; the log's Format renders hash-only entries.
func (pe *PermissionEngine) ClassifierAuditLog() *classifierAuditLog {
	return pe.classifierAudit
}

// PermissionMetrics returns the engine's metrics, or nil if disabled.
func (pe *PermissionEngine) PermissionMetrics() *metrics.PermissionMetrics {
	return pe.Metrics
}

// workflowGuard builds the workflow-layer spec guard from this engine's
// spec-workflow state. The guard logic itself lives in workflow_guard.go;
// the engine only invokes it as a named decision step.
func (pe *PermissionEngine) workflowGuard() SpecWorkflowGuard {
	return SpecWorkflowGuard{
		Stage:      pe.Stage,
		Slug:       pe.SpecSlug,
		Done:       int(pe.specDone),
		AllowTests: pe.specAllowTests,
		Prompt:     pe.promptDecisionWithSummary,
	}
}

// SpecStageDecision is the exported entry point used by the session/tool
// execution layer. It delegates to the workflow-layer SpecWorkflowGuard.
// It never prompts: DecisionAsk means that CheckTool has to ask the user.
func (pe *PermissionEngine) SpecStageDecision(ctx context.Context, tc ToolCallInfo, toolName string) (Decision, bool) {
	guard := pe.workflowGuard()
	guard.Prompt = func(context.Context, ToolCallInfo, string) Decision {
		return Decision{Outcome: DecisionAsk, Reason: ReasonUserPrompt, Message: "Permission approval required."}
	}
	return guard.Evaluate(ctx, tc, toolName)
}

func (pe *PermissionEngine) phaseGatesPass() bool {
	if pe.SpecSlug == "" {
		return false
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	planPath := filepath.Join(cwd, ".reflect", "specs", pe.SpecSlug, "plan.md")
	data, err := os.ReadFile(planPath)
	if err != nil {
		return false
	}
	content := strings.ToLower(string(data))
	hasSimplicity := strings.Contains(content, "simplicity") || strings.Contains(content, "≤3") || strings.Contains(content, "<=3")
	hasAntiAbstraction := strings.Contains(content, "anti-abstraction") || strings.Contains(content, "framework directly")
	hasIntegrationFirst := strings.Contains(content, "integration-first") || strings.Contains(content, "contract")
	hasComplexityTracking := strings.Contains(content, "complexity tracking") || strings.Contains(content, "justification")
	return hasSimplicity && hasAntiAbstraction && hasIntegrationFirst && hasComplexityTracking
}

func (pe *PermissionEngine) unresolvedClarifications() int {
	return unresolvedClarificationsForSlug(pe.SpecSlug)
}

// checkPreToolHooks runs decision hooks for PreToolUse / pre_tool.
// Returns (denied, reason).
func (pe *PermissionEngine) checkPreToolHooks(tc ToolCallInfo) (bool, string) {
	data := map[string]interface{}{
		"tool":    tc.Name,
		"tool_id": tc.ID,
		"args":    tc.Args,
	}
	// Matchers accepting PreToolUse or pre_tool both match via CanonicalEvent.
	d := hooks.ExecuteDecisionHooks(string(hooks.EventPreTool), data)
	if d == nil {
		return false, ""
	}
	switch d.Action {
	case hooks.ActionDeny:
		msg := d.Message
		if msg == "" {
			msg = d.Reason
		}
		if msg == "" {
			msg = "Permission denied (PreToolUse hook)."
		}
		return true, msg
	default:
		// allow / modify / instruct: do not grant; continue pipeline.
		// Modify of args is applied later by stream layer if needed.
		return false, ""
	}
}

// nobodyToAsk refuses a call that needs approval in a run without a user.
const nobodyToAsk = "Not run: this needs approval, and nobody can give it in this run. The user can allow it beforehand, with a permission rule or a higher autonomy level."

// defaultPromptTimeout is PermissionEngine.PromptTimeout's default.
const defaultPromptTimeout = 5 * time.Minute

func (pe *PermissionEngine) promptDecision(ctx context.Context, tc ToolCallInfo) Decision {
	return pe.promptDecisionWithSummary(ctx, tc, ToolSummary(tc.Name, tc.Args))
}

func (pe *PermissionEngine) promptDecisionWithSummary(ctx context.Context, tc ToolCallInfo, summary string) Decision {
	// Approval-as-data (P1-2): persist the pending record before prompting
	// so a crash mid-prompt resumes as a re-prompt, not a lost or silently
	// granted approval. The hook returns true only when a previously
	// approved persisted record for this exact tool call revalidates
	// (args hash + policy version + expiry + integrity + chain); anything
	// else falls through to the interactive prompt below (fail-closed).
	var pending *PendingApproval
	if pe.ApprovalHook != nil {
		rec := pe.NewPendingApproval(tc, time.Now().UTC())
		pending = &rec
		if pe.ApprovalHook(rec) {
			return Decision{Outcome: DecisionAllow, Reason: ReasonUserPrompt, Approved: true}
		}
	}
	if pe.PromptFn == nil {
		return Decision{Outcome: DecisionDeny, Reason: ReasonPromptUnavailable, Message: nobodyToAsk}
	}
	resp := make(chan bool, 1)
	pe.PromptFn(PermissionRequest{
		Context: ctx,
		PermissionRequest: contracts.PermissionRequest{
			ToolName: tc.Name,
			ToolID:   tc.ID,
			Summary:  summary,
			Identity: rememberedIdentity(tc),
		},
		Args:     tc.Args,
		Response: resp,
	})
	var expired <-chan time.Time
	if pe.PromptTimeout >= 0 {
		expired = time.After(cmp.Or(pe.PromptTimeout, defaultPromptTimeout))
	}
	select {
	case allowed := <-resp:
		if pending != nil && pe.ApprovalHook != nil {
			status := ApprovalStatusRejected
			if allowed {
				status = ApprovalStatusApproved
			}
			pe.ApprovalHook(pending.WithStatus(status, time.Now().UTC()))
		}
		if !allowed {
			return Decision{Outcome: DecisionDeny, Reason: ReasonUserPrompt, Message: "Permission denied by user."}
		}
		return Decision{Outcome: DecisionAllow, Reason: ReasonUserPrompt, Approved: true}
	case <-ctx.Done():
		return Decision{Outcome: DecisionDeny, Reason: ReasonUserPrompt, Message: "Permission prompt cancelled."}
	case <-expired:
		return Decision{Outcome: DecisionDeny, Reason: ReasonUserPrompt, Message: "Permission prompt timed out."}
	}
}

// detectPhases counts numbered phase sections in tasks.md.
func detectPhases(slug string) int {
	if slug == "" {
		return 0
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 0
	}
	tasksPath := filepath.Join(cwd, ".reflect", "specs", slug, "tasks.md")
	data, err := os.ReadFile(tasksPath) // #nosec G304 -- path provided by caller via tool/task parameters, inherent to this dev CLI's file operations
	if err != nil {
		return 0
	}
	return len(rePhaseSection.FindAllString(string(data), -1))
}

var rePhaseSection = regexp.MustCompile(`(?m)^## \d+\.`)

// specApprovalSummary reads spec.md/plan.md/tasks.md from the active spec's
// directory and builds a short preview for the ApproveImplementation
// prompt, so approving isn't a blind yes/no — the user sees what they're
// actually signing off on. Falls back to a plain name if the slug is empty
// or the files can't be read (e.g. deleted after being written).
func specApprovalSummary(slug string) string {
	phases := detectPhases(slug)
	if slug == "" {
		return "ApproveImplementation"
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "ApproveImplementation"
	}
	dir := filepath.Join(cwd, ".reflect", "specs", slug)

	var b strings.Builder
	for _, f := range []string{"learnings.md", "interview.md", "proposal.md", "spec.md", "design.md", "plan.md", "tasks.md"} {
		content, err := os.ReadFile(filepath.Join(dir, f)) // #nosec G304 -- path provided by caller via tool/task parameters, inherent to this dev CLI's file operations
		if err != nil {
			continue
		}
		preview := strings.TrimSpace(string(content))
		const maxPreview = 300
		if len(preview) > maxPreview {
			preview = toolsafety.TruncateToUTF8Boundary(preview, maxPreview) + "..."
		}
		fmt.Fprintf(&b, "## %s\n%s\n\n", f, preview)
	}
	mockupsDir := filepath.Join(dir, "mockups")
	if files, err := mockup.ListFiles(mockupsDir); err == nil && len(files) > 0 {
		rec, approved, _ := mockup.LoadApproval(mockupsDir)
		status := "draft"
		if approved {
			status = "approved"
		}
		fmt.Fprintf(&b, "## mockups (%s)\nFiles: %s\n", status, strings.Join(files, ", "))
		if rec.Notes != "" {
			fmt.Fprintf(&b, "Notes: %s\n", rec.Notes)
		}
		b.WriteByte('\n')
	}
	if phases > 0 {
		fmt.Fprintf(&b, "Phases: %d\n", phases)
	}
	if b.Len() == 0 {
		return "ApproveImplementation"
	}
	return strings.TrimSpace(b.String())
}

// AdvancePhase increments the phase gate when the model completes the
// current phase's tasks and calls AdvancePhase.
func (pe *PermissionEngine) AdvancePhase() {
	if pe.Phase < pe.Phases {
		pe.Phase++
	}
}

// PhaseProgress returns a summary of phase completion for display.
func (pe *PermissionEngine) PhaseProgress() string {
	if pe.Phases <= 0 {
		return ""
	}
	return fmt.Sprintf("Phase %d/%d", pe.Phase, pe.Phases)
}

// AdvanceSpecStage updates Stage based on which spec-workflow tool the
// model just executed successfully. Called by stream_tool_exec.go — plays
// the same role ApplyToolState played for the old Plan Mode.
func (pe *PermissionEngine) AdvanceSpecStage(name string) {
	if canonicalToolName(name) == "SpecReset" {
		pe.Stage = SpecStageNone
		pe.SpecSlug = ""
		pe.specDone = 0
		pe.Phase = 0
		pe.Phases = 0
		pe.Revision++
		return
	}
	w := SpecWorkflow{Stage: pe.Stage, Slug: pe.SpecSlug, Done: pe.specDone}
	if err := w.Transition(name, pe.SpecSlug); err != nil {
		return
	}
	pe.Stage, pe.SpecSlug, pe.specDone = w.Stage, w.Slug, w.Done
	pe.Revision++
	if canonicalToolName(name) == "ApproveImplementation" {
		pe.Phase = 1
		pe.Phases = detectPhases(pe.SpecSlug)
	}
	if canonicalToolName(name) == "Plan" {
		if pe.unresolvedClarifications() > 0 {
			pe.Stage = SpecStageDesign
		} else if !pe.phaseGatesPass() {
			pe.Stage = SpecStageDesign
		}
	}
}

// RestoreSpecWorkflow installs the serialized workflow state carried by a
// parent policy snapshot. The completion mask is private to this package, so
// callers provide its stable integer representation.
func (pe *PermissionEngine) RestoreSpecWorkflow(stage SpecStage, slug string, doneMask int) {
	if pe == nil {
		return
	}
	pe.Stage = stage
	pe.SpecSlug = slug
	pe.specDone = specDone(doneMask)
}

// ResetSpecWorkflow clears every spec-workflow field, including the parallel
// stage completion mask that must not leak into a later workflow.
func (pe *PermissionEngine) ResetSpecWorkflow() {
	if pe == nil {
		return
	}
	pe.Stage = SpecStageNone
	pe.SpecSlug = ""
	pe.specDone = 0
	pe.Phase = 0
	pe.Phases = 0
	pe.Revision++
}

// ToolCallInfo is a minimal struct for permission checking.
type ToolCallInfo struct {
	Name string
	ID   string
	Args map[string]interface{}
	// WorkingDir is the workspace of the session: relative paths and path
	// rules start there. Empty means the directory of the process.
	WorkingDir string
}
