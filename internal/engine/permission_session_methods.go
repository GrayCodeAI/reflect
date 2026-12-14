package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

// specWorkflowModelTools are promoted onto the model-visible tool surface
// whenever a /spec workflow is active so lazy tool visibility never hides
// required spec-stage tools from the model.
var specWorkflowModelTools = []string{
	"Proposal", "Constitution", "SpecInterview", "SpecMockup", "Specify", "Design",
	"Plan", "Tasks", "ApproveImplementation", "SpecAdvancePhase", "SpecRestart",
	"SpecStatus", "SpecEdit", "SpecList", "SpecReset", "SpecConfig", "SpecProgress",
	"AskUserQuestion",
}

// specConfigForPrompt loads the user's spec configuration and returns it
// formatted for injection into the system prompt. Returns "" if no config
// exists or all fields are empty.
func specConfigForPrompt() string {
	cfg := spec.LoadSpecConfig()
	return cfg.FormatForPrompt()
}

// specStageSystemPrompt is appended to the system prompt (ephemerally) while
// a spec workflow is active and not yet approved for implementation. It
// steers the model through the full spec-driven workflow.
const specStageSystemPrompt = "\n\n## Spec Stage (workflow gate)\n" +
	"You are working through a spec-driven workflow. Research is unrestricted, but write/execute tools are blocked until you complete the workflow. " +
	"Do NOT try to one-shot a complex build from vague assumptions — interview first, align on concrete design/flows, break down cleanly in the main thread, and build piece by piece.\n" +
	"\n\n### Workflow\n" +
	"1. **Discovery & Interview** (before writing anything): " +
	"Interview the user proactively when the request is ambiguous, complex, or has meaningful UX/architecture tradeoffs. " +
	"Use the `AskUserQuestion` tool with concrete options and tradeoffs (one focused question or tight batch at a time). " +
	"Record locked-in answers and decisions durably with `SpecInterview` (action='record') so they survive across turns and stages. " +
	"If the user says 'you decide' or gives you freedom, make reasonable choices based on the codebase context and record those assumptions.\n" +
	"2. **Proposal**: Call `Proposal` to write proposal.md — establish WHY this change is needed (problem, goals, scope, success criteria).\n" +
	"3. **Constitution**: Call `Constitution` with action='init' to create the project constitution if none exists. " +
	"The constitution defines non-negotiable rules that guide all subsequent decisions.\n" +
	"4. **Specify** + **Design** + **Interactive HTML Mockups** (parallel): After Proposal and Constitution, call both `Specify` (requirements — WHAT the system does) and `Design` (technical approach — HOW). " +
	"For UI- or flow-heavy work, also use `SpecMockup` (action='write'/'preview') to build clickable standalone HTML+CSS+JS prototypes covering the core flows and visual feel, iterate with the user in their browser until it feels right, and lock them in with `SpecMockup` (action='approve').\n" +
	"5. **Plan**: Call `Plan` with your implementation plan to write plan.md. Requires both Specify and Design to be complete. " +
	"Plan must document phase gate compliance (Simplicity, Anti-Abstraction, Integration-First).\n" +
	"6. **Tasks**: Call `Tasks` with a piece-by-piece phase breakdown (`## 1. Phase ...`, `- [ ]` checkboxes) to write tasks.md.\n" +
	"7. **Approve**: Call `ApproveImplementation` to ask the user to approve moving to implementation. " +
	"Only after they approve will Write/Edit/Bash be permitted.\n" +
	"\n### Quality checks\n" +
	"- Proposal should be concise (1-2 pages) focusing on WHY.\n" +
	"- Spec should focus on WHAT (requirements, scenarios), not HOW.\n" +
	"- Design should focus on HOW (architecture, decisions, trade-offs).\n" +
	"- Requirements should use EARS notation (The system shall... / WHEN...THEN...).\n" +
	"- Each requirement gets a REQ-XXX.Y.Z identifier for traceability.\n" +
	"- Requirements should be testable, unambiguous, with measurable success criteria.\n" +
	"- Edge cases, scope boundaries, and assumptions should be documented.\n" +
	"- Tasks must use `- [ ]` checkbox format grouped into verifiable phases and reference REQ IDs.\n" +
	"- Use [NEEDS CLARIFICATION: question] markers instead of guessing (max 3 at a time).\n" +
	"\nUse `SpecConfig` tool to check user's language/framework/methodology/architecture preferences. " +
	"Use `SpecInterview` to record/read user Q&A decisions. " +
	"Use `SpecMockup` to build, live-preview, and approve interactive HTML prototypes. " +
	"Use `SpecList` to see existing specs. Use `SpecEdit` to refine artifacts mid-workflow. " +
	"Use `Constitution` tool to create/update project governing principles."

// constitutionCache caches the on-disk constitution.md contents keyed by path
// + mtime, so the per-turn prompt assembly (constitutionForPrompt) does not
// re-read an unchanged file from disk every turn. The file only changes when
// the spec tools rewrite it, so mtime is a sufficient invalidation signal.
var constitutionCache = struct {
	sync.Mutex
	path    string
	modTime time.Time
	content string
}{}

func constitutionForPrompt(slug string) string {
	if slug == "" {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	path := filepath.Join(cwd, ".reflect", "specs", slug, "constitution.md")

	constitutionCache.Lock()
	if constitutionCache.path == path {
		if info, statErr := os.Stat(path); statErr == nil && info.ModTime().Equal(constitutionCache.modTime) {
			content := constitutionCache.content
			constitutionCache.Unlock()
			return content
		}
	}
	constitutionCache.Unlock()

	data, err := os.ReadFile(path) // #nosec G304 -- path derived from active spec slug under cwd/.reflect/specs
	if err != nil {
		return ""
	}
	formatted := "\n\n## Project Constitution (active)\n" +
		"The following constitution governs all decisions in this spec workflow. " +
		"Every artifact you create must comply with these principles.\n\n" +
		string(data)
	if info, statErr := os.Stat(path); statErr == nil {
		constitutionCache.Lock()
		constitutionCache.path = path
		constitutionCache.modTime = info.ModTime()
		constitutionCache.content = formatted
		constitutionCache.Unlock()
	}
	return formatted
}

const maxSpecArtifactPromptBytes = 16 * 1024

func readBoundedSpecArtifact(slug, filename string) string {
	if slug == "" {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(cwd, ".reflect", "specs", slug, filename)) // #nosec G304 -- active spec artifact under cwd/.reflect/specs
	if err != nil || len(data) == 0 {
		return ""
	}
	text := string(data)
	if len(text) > maxSpecArtifactPromptBytes {
		text = toolsafety.TruncateToUTF8Boundary(text, maxSpecArtifactPromptBytes) + "\n\n...(truncated; read full file from disk if needed)"
	}
	return text
}

func specInterviewForPrompt(slug string) string {
	text := readBoundedSpecArtifact(slug, "interview.md")
	if text == "" {
		return ""
	}
	return "\n\n## Recorded Spec Interview Decisions\n" +
		"Honor these locked-in answers from the user interview unless the user explicitly revises them.\n\n" +
		text
}

func specLearningsForPrompt(slug string) string {
	text := readBoundedSpecArtifact(slug, "learnings.md")
	if text == "" {
		return ""
	}
	return "\n\n## Learnings From Prior Attempt (Restart Context)\n" +
		"This spec was restarted after an earlier attempt diverged. Apply these lessons directly so we do not repeat the same mistakes.\n\n" +
		text
}

func specMockupsForPrompt(slug string) string {
	if slug == "" {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	dir := filepath.Join(cwd, ".reflect", "specs", slug, "mockups")
	files, err := mockup.ListFiles(dir)
	if err != nil || len(files) == 0 {
		return ""
	}
	rec, approved, _ := mockup.LoadApproval(dir)
	var b strings.Builder
	b.WriteString("\n\n## Interactive HTML Mockups\n")
	if approved {
		b.WriteString("Status: **APPROVED** — treat these prototypes as the visual and behavioral reference for design and implementation.\n")
	} else {
		b.WriteString("Status: draft (in iteration — use `SpecMockup` action='approve' once the user confirms the flows feel right).\n")
	}
	fmt.Fprintf(&b, "Directory: `.reflect/specs/%s/mockups/`\n", slug)
	fmt.Fprintf(&b, "Files: %s\n", strings.Join(files, ", "))
	if rec.Notes != "" {
		fmt.Fprintf(&b, "Approval notes: %s\n", rec.Notes)
	}
	if srv, ok := mockup.DefaultManager().Get(slug); ok {
		fmt.Fprintf(&b, "Live preview URL: %s\n", srv.URL())
	}
	return b.String()
}

func specImplementingContextPrompt(slug string, curPhase, totalPhases int) string {
	if slug == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Active Spec Implementation (Piece-by-Piece Mode)\n")
	fmt.Fprintf(&b, "Active spec: `%s` (`.reflect/specs/%s/` — `spec.md`, `design.md`, `plan.md`, `tasks.md`)\n", slug, slug)
	if totalPhases > 0 {
		fmt.Fprintf(&b, "Current phase checkpoint: **Phase %d of %d**\n", curPhase, totalPhases)
	}
	b.WriteString("\n### Execution rules\n")
	b.WriteString("- Build **one phase / slice at a time** — do NOT attempt to one-shot all phases in a single unverified pass.\n")
	b.WriteString("- For the current phase: implement only that slice, run targeted verification (tests/build), mark completed checkboxes (`- [x]`) in `tasks.md`, summarize what was verified, and call `SpecAdvancePhase` to advance.\n")
	b.WriteString("- Keep task decomposition in this main thread; only spin off parallel child sessions (`Agent`/`MultiAgent` with `isolation='worktree'`) when cleanly separable, independent slices have a clear interface contract.\n")
	b.WriteString("- If the implementation diverges significantly from the spec/design or reveals broken assumptions, stop patching and call `SpecRestart` (requires user confirmation) to archive this attempt and restart cleanly with `learnings.md`.\n")

	if cwd, err := os.Getwd(); err == nil {
		if data, readErr := os.ReadFile(filepath.Join(cwd, ".reflect", "specs", slug, "tasks.md")); readErr == nil { // #nosec G304 -- active spec slug under cwd/.reflect/specs
			tasks := spec.ParseTasks(string(data))
			if len(tasks) > 0 {
				var remaining []string
				for _, t := range tasks {
					if !t.Completed {
						remaining = append(remaining, fmt.Sprintf("[%s] %s", t.Phase, t.Description))
					}
				}
				if len(remaining) > 0 {
					limit := len(remaining)
					if limit > 12 {
						limit = 12
					}
					b.WriteString("\n### Unchecked tasks from tasks.md\n")
					for _, line := range remaining[:limit] {
						fmt.Fprintf(&b, "- [ ] %s\n", line)
					}
					if len(remaining) > limit {
						fmt.Fprintf(&b, "- ...and %d more\n", len(remaining)-limit)
					}
				}
			}
		}
	}
	return b.String()
}

func (s *Session) SetMaxTurns(turns int) error {
	if turns < 0 {
		return fmt.Errorf("max turns must be non-negative")
	}
	if s.LifecycleSvc() != nil {
		s.LifecycleSvc().Limits().SetMaxTurns(turns)
	}
	return nil
}

func (s *Session) SetMaxBudgetUSD(amount float64) error {
	if amount < 0 {
		return fmt.Errorf("max budget must be non-negative")
	}
	if s.LifecycleSvc() != nil {
		s.LifecycleSvc().Limits().SetMaxBudgetUSD(amount)
	}
	if tracker := s.currentUsageTracker(); tracker != nil {
		limits := tracker.GetLimits()
		limits.CostUSD = amount
		tracker.SetLimits(limits)
	}
	// P1-11 unification: the per-session budget cap and the UsageLimits
	// cost cap are one cap. Sync into the usage budget when configured so
	// both enforcement points observe the same value.
	if ub := s.usageBudgetIfSet(); ub != nil {
		ub.SetCostLimit(amount)
	}
	return nil
}

// ApplyUsageSettings optionally enables token-engine usage ceilings.
// Values: 0 or -1 leave/disable the ceiling (provider owns rate limits);
// >0 opts into a local cap.
func (s *Session) ApplyUsageSettings(hourly, daily, session int) {
	if s == nil {
		return
	}
	if hourly == 0 && daily == 0 && session == 0 {
		return
	}
	tracker := s.ensureUsageTracker()
	limits := tracker.GetLimits()
	if hourly == -1 {
		limits.HourlyTokens = 0
	} else if hourly > 0 {
		limits.HourlyTokens = hourly
	}
	if daily == -1 {
		limits.DailyTokens = 0
	} else if daily > 0 {
		limits.DailyTokens = daily
	}
	if session == -1 {
		limits.SessionTokens = 0
	} else if session > 0 {
		limits.SessionTokens = session
	}
	tracker.SetLimits(limits)
}

func (s *Session) exceededBudget() bool {
	return s.LifecycleSvc().Limits().MaxBudgetUSD() > 0 && s.Cost.Total() > s.LifecycleSvc().Limits().MaxBudgetUSD()
}

func pathArgument(args map[string]interface{}) (string, bool) {
	if p, ok := args["path"].(string); ok && p != "" {
		return p, true
	}
	if p, ok := args["file_path"].(string); ok && p != "" {
		return p, true
	}
	return "", false
}

func canonicalToolName(name string) string {
	return permissions.CanonicalToolName(name)
}
