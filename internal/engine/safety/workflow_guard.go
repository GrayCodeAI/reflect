package safety

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// SpecWorkflowGuard is the workflow/session-layer spec-stage gate, extracted
// from PermissionEngine.evaluateToolDecision (P0-1). It decides which tools
// are relevant at the active spec stage; the permission engine only invokes
// it as one named step in its decision order
// (governance → never-allow → hooks → spec guard → destructive hard floor →
// rules → mode/classifier → bypass → prompt).
//
// The tool execution layer (internal/engine/tool_service.go) also consults
// the guard, via PermissionService.SpecStageDecision, before the permission
// check — defense in depth. The guard is a pure function of the workflow
// state below plus the spec directory on disk; it holds no permission
// policy of its own.
type SpecWorkflowGuard struct {
	Stage      SpecStage
	Slug       string
	Done       int // serialized specDone bitmask
	AllowTests bool
	// Prompt, when set, is invoked for ApproveImplementation (the one
	// spec tool that always asks the user, regardless of autonomy mode).
	Prompt func(ctx context.Context, tc ToolCallInfo, summary string) Decision
}

// Evaluate returns (decision, true) when the spec stage applies and the
// decision is final; otherwise (zero, false) and the caller continues with
// the normal permission flow.
func (g SpecWorkflowGuard) Evaluate(ctx context.Context, tc ToolCallInfo, toolName string) (Decision, bool) {
	toolName = canonicalToolName(toolName)
	if g.Stage == SpecStageNone {
		return Decision{}, false
	}
	// SpecRestart is available at any active spec stage (including
	// Implementing) and always prompts the user explicitly for confirmation.
	if toolName == "SpecRestart" {
		if g.Prompt == nil {
			return Decision{Outcome: DecisionDeny, Reason: ReasonPromptUnavailable, Message: "Permission prompt unavailable."}, true
		}
		summary := fmt.Sprintf("Restart spec %q (archive current attempt and carry learnings into a fresh Proposal)", g.Slug)
		if reason, ok := tc.Args["reason"].(string); ok && strings.TrimSpace(reason) != "" {
			summary += "\nReason: " + strings.TrimSpace(reason)
		}
		return g.Prompt(ctx, tc, summary), true
	}
	if g.Stage == SpecStageImplementing {
		return Decision{}, false
	}
	switch toolName {
	case "Proposal", "Specify", "Design", "Plan", "Tasks", "AskUserQuestion", "SpecInterview", "SpecMockup", "SpecAdvancePhase", "SpecStatus", "SpecEdit", "SpecList", "SpecReset", "SpecConfig", "Clarify", "Analyze", "Checklist", "Constitution", "Converge":
		if !g.toolAllowed(toolName) {
			return Decision{Outcome: DecisionDeny, Reason: ReasonSpecGate, Message: g.denialReason(toolName)}, true
		}
		return Decision{Outcome: DecisionAllow, Reason: ReasonSpecGate}, true
	case "ApproveImplementation":
		if g.Stage != SpecStageTasks {
			return Decision{Outcome: DecisionDeny, Reason: ReasonSpecGate, Message: "Spec stage active: ApproveImplementation is available only after Tasks completes."}, true
		}
		if g.Prompt == nil {
			return Decision{Outcome: DecisionDeny, Reason: ReasonPromptUnavailable, Message: "Permission prompt unavailable."}, true
		}
		return g.Prompt(ctx, tc, specApprovalSummary(g.Slug)), true
	default:
		if tool.IsReadOnly(tc.Name) {
			return Decision{Outcome: DecisionAllow, Reason: ReasonSpecGate}, true
		}
		if g.AllowTests && tc.Name == "Bash" {
			if cmd, ok := tc.Args["command"].(string); ok && isSafeTestCommand(cmd) {
				return Decision{Outcome: DecisionAllow, Reason: ReasonSpecGate}, true
			}
		}
		return Decision{Outcome: DecisionDeny, Reason: ReasonSpecGate, Message: "Spec stage active: only spec workflow tools (and reads) are allowed until ApproveImplementation. Tip: finish the current spec stage, then run ApproveImplementation to unlock edits."}, true
	}
}

func (g SpecWorkflowGuard) toolAllowed(toolName string) bool {
	switch toolName {
	case "Proposal":
		return g.Stage == SpecStageNone || g.Stage == SpecStageProposal
	case "Specify", "Design":
		if g.Slug != "" && !constitutionExistsForSlug(g.Slug) {
			return false
		}
		return g.Stage >= SpecStageProposal && g.Stage < SpecStagePlan
	case "Plan":
		return specDone(g.Done)&(doneSpecify|doneDesign) == doneSpecify|doneDesign
	case "Tasks":
		return g.Stage == SpecStagePlan
	default:
		return true
	}
}

func (g SpecWorkflowGuard) denialReason(toolName string) string {
	switch toolName {
	case "Proposal":
		return "Proposal is only available when no spec workflow is active."
	case "Specify", "Design":
		if g.Slug != "" && !constitutionExistsForSlug(g.Slug) {
			return "Constitution required: call Constitution tool with action='init' before Specify/Design."
		}
		return "Spec stage active: Specify/Design require Proposal and must complete before Plan."
	case "Plan":
		if specDone(g.Done)&(doneSpecify|doneDesign) != doneSpecify|doneDesign {
			return "Spec stage active: Plan requires both Specify and Design to be complete."
		}
		if n := unresolvedClarificationsForSlug(g.Slug); n > 0 {
			return fmt.Sprintf("Spec stage active: resolve %d [NEEDS CLARIFICATION] marker(s) before advancing to Plan.", n)
		}
		return "Spec stage active: Plan phase gates not documented."
	case "Tasks":
		return "Spec stage active: Tasks is available only after Plan completes."
	default:
		return "Spec stage active: tool is not available at the current stage."
	}
}

// specTestRules are the commands AllowTests lets through before the
// implementation is approved.
var specTestRules = []string{
	"go test*", "npm test*", "npm run test*", "pytest*", "cargo test*",
	"mix test*", "bun test*", "deno test*", "npx jest*", "npx vitest*",
	"make test*", "bundle exec rspec*",
}

// isSafeTestCommand reports whether a Bash line runs tests and nothing else.
// Used to gate test runs during spec stage.
func isSafeTestCommand(cmd string) bool {
	return permissions.AllowRulesMatch("Bash", specTestRules, strings.ToLower(cmd))
}

func constitutionExistsForSlug(slug string) bool {
	if slug == "" {
		return false
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	path := filepath.Join(cwd, ".reflect", "specs", slug, "constitution.md")
	_, err = os.Stat(path)
	return err == nil
}

func unresolvedClarificationsForSlug(slug string) int {
	if slug == "" {
		return 0
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 0
	}
	specPath := filepath.Join(cwd, ".reflect", "specs", slug, "spec.md")
	data, err := os.ReadFile(specPath)
	if err != nil {
		return 0
	}
	matches := reNeedsClarify.FindAllString(string(data), -1)
	return len(matches)
}
