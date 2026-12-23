package engine

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	ctxrepomap "github.com/GrayCodeAI/reflect/internal/context/repomap"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	policycontracts "github.com/GrayCodeAI/reflect/internal/contracts/policy"

	engagent "github.com/GrayCodeAI/reflect/internal/engine/agent"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/prompts"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

// WireAgentTool sets up typed sub-agent spawning via SpawnController.
// Modes: explore (read-only research), plan (read-only planning), general-purpose (full tools).
// Faces and tools should prefer Session.SpawnController() for new call sites.
func (s *Session) WireAgentTool() {
	_ = s.ensureBackgroundManager()
	// SpawnController.Spawn uses spawnSubAgentRequest; the tool AgentSpawnFn
	// remains the thin adapter so AgentTool/MultiAgent keep working.
	s.Tools().SetAgentSpawnFn(func(ctx context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
		return s.spawnSubAgentRequest(ctx, req, s.agentDepth)
	})
}

// ensureBackgroundManager lazily attaches a BackgroundAgentManager on ToolService.
func (s *Session) ensureBackgroundManager() *tool.BackgroundAgentManager {
	if s.Tools() == nil {
		return nil
	}
	return s.Tools().EnsureBackgroundManager()
}

// spawnSubAgentRequest is the typed entrypoint used by the Agent tool.
func (s *Session) spawnSubAgentRequest(ctx context.Context, req agentcontracts.SpawnRequest, depth int) (agentcontracts.SpawnResult, error) {
	norm, err := req.Normalize()
	if err != nil {
		return agentcontracts.SpawnResult{Status: agentcontracts.StatusFailed, Error: err.Error()}, err
	}
	mode := mapContractsType(norm.SubagentType)
	start := time.Now()

	// Record attempted delegation even when its preset or workspace is invalid.
	if j := s.Persistence().Journal(); j != nil {
		j.AppendToolWorkflowAgentStart(string(norm.SubagentType))
	}

	subStartErr := hooks.Execute(ctx, hooks.EventSubagentStart, map[string]interface{}{
		"subagent_type": string(norm.SubagentType),
		"prompt":        norm.Prompt,
		"isolation":     string(norm.Isolation),
		"depth":         depth,
	})
	if j := s.Persistence().Journal(); j != nil {
		hookErr := ""
		if subStartErr != nil {
			hookErr = subStartErr.Error()
		}
		j.AppendHookResult(string(hooks.EventSubagentStart), hookErr)
	}

	outcome, err := s.spawnSubAgent(ctx, norm, mode, depth)
	res := agentcontracts.SpawnResult{
		SubagentID:     outcome.childSessionID,
		ChildSessionID: outcome.childSessionID,
		SubagentType:   string(norm.SubagentType),
		DurationMs:     time.Since(start).Milliseconds(),
		Output:         outcome.output,
		Summary:        toolsafety.TruncateToUTF8Boundary(outcome.output, 200),
		WorktreePath:   outcome.worktreePath,
		WorktreeBranch: outcome.worktreeBranch,
		WorktreeKept:   outcome.worktreeKept,
	}
	if err != nil {
		res.Status = agentcontracts.StatusFailed
		res.Error = err.Error()
		if j := s.Persistence().Journal(); j != nil {
			j.AppendToolWorkflowAgentEnd(string(norm.SubagentType))
			j.AppendHookInvoked(string(hooks.EventSubagentStop))
			j.AppendHookInvoked(string(hooks.EventFailure))
		}
		subStopErr := hooks.Execute(ctx, hooks.EventSubagentStop, map[string]interface{}{
			"subagent_type": string(norm.SubagentType),
			"status":        res.Status,
			"error":         res.Error,
		})
		if j := s.Persistence().Journal(); j != nil {
			hookErr := ""
			if subStopErr != nil {
				hookErr = subStopErr.Error()
			}
			j.AppendHookResult(string(hooks.EventSubagentStop), hookErr)
		}
		failErr := hooks.Execute(ctx, hooks.EventFailure, map[string]interface{}{
			"source": "subagent",
			"error":  res.Error,
		})
		if j := s.Persistence().Journal(); j != nil {
			hookErr := ""
			if failErr != nil {
				hookErr = failErr.Error()
			}
			j.AppendHookResult(string(hooks.EventFailure), hookErr)
		}
		return res, err
	}
	res.Status = agentcontracts.StatusCompleted
	if outcome.incomplete != nil {
		res.Error = outcome.incomplete.Error()
	}
	if j := s.Persistence().Journal(); j != nil {
		j.AppendToolWorkflowAgentEnd(string(norm.SubagentType))
		j.AppendHookInvoked(string(hooks.EventSubagentStop))
	}
	subStopErr := hooks.Execute(ctx, hooks.EventSubagentStop, map[string]interface{}{
		"subagent_type": string(norm.SubagentType),
		"status":        res.Status,
		"duration_ms":   res.DurationMs,
	})
	if j := s.Persistence().Journal(); j != nil {
		hookErr := ""
		if subStopErr != nil {
			hookErr = subStopErr.Error()
		}
		j.AppendHookResult(string(hooks.EventSubagentStop), hookErr)
	}
	return res, nil
}

func mapContractsType(t agentcontracts.SubagentType) engagent.SubAgentMode {
	switch t {
	case agentcontracts.TypePlan:
		return engagent.SubAgentPlan
	case agentcontracts.TypeGeneralPurpose:
		return engagent.SubAgentGeneral
	default:
		return engagent.SubAgentExplore
	}
}

type subAgentOutcome struct {
	output         string
	incomplete     error // why the run ended before the task was done
	childSessionID string
	worktreePath   string
	worktreeBranch string
	worktreeKept   bool
}

var reChildBranchSlug = regexp.MustCompile(`[^a-z0-9]+`)

func generateChildSessionID() string {
	var b [6]byte
	if _, err := cryptorand.Read(b[:]); err == nil {
		return "child-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("child-%d", time.Now().UnixNano())
}

func defaultChildBranchName(description string) string {
	slug := strings.ToLower(strings.TrimSpace(description))
	slug = reChildBranchSlug.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 28 {
		slug = strings.TrimRight(slug[:28], "-")
	}
	if slug == "" {
		return ""
	}
	var b [2]byte
	_, _ = cryptorand.Read(b[:])
	return fmt.Sprintf("reflect/child-%s-%s", slug, hex.EncodeToString(b[:]))
}

func (s *Session) approvePlanChildSpawn(ctx context.Context, norm agentcontracts.Normalized) error {
	permFn := s.PermSvc().PermissionFn()
	if permFn == nil {
		return fmt.Errorf("Plan mode requires explicit user approval to spawn a write-capable child session (permission prompt unavailable)")
	}
	label := norm.Description
	if label == "" {
		label = toolsafety.TruncateToUTF8Boundary(norm.Prompt, 80)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Spawn write-capable child session from Plan mode: %s\n", label)
	fmt.Fprintf(&b, "Type: %s | Isolation: %s", norm.SubagentType, norm.Isolation)
	if norm.Branch != "" {
		fmt.Fprintf(&b, " | Branch: %s", norm.Branch)
	}
	fmt.Fprintf(&b, "\nTask: %s", toolsafety.TruncateToUTF8Boundary(norm.Prompt, 240))

	resp := make(chan bool, 1)
	permFn(safety.PermissionRequest{
		Context: ctx,
		PermissionRequest: policycontracts.PermissionRequest{
			ToolName: "Agent",
			Summary:  b.String(),
			Identity: fmt.Sprintf("Agent:plan-child:%s:%s", norm.SubagentType, label),
		},
		Response: resp,
	})
	select {
	case allowed := <-resp:
		if !allowed {
			return fmt.Errorf("Plan mode child-session spawn denied by user")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) buildChildContextSection(explicit []string) string {
	var paths []string
	seen := make(map[string]bool)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	for _, f := range explicit {
		add(f)
	}

	repoDir := s.WorkingDir()
	if repoDir == "" {
		repoDir, _ = os.Getwd()
	}
	if repoDir != "" {
		if slug := s.PermSvc().SpecSlug(); slug != "" {
			specBase := filepath.Join(repoDir, ".reflect", "specs", slug)
			for _, f := range []string{"spec.md", "design.md", "plan.md", "tasks.md", "interview.md", "learnings.md"} {
				p := filepath.Join(specBase, f)
				if _, err := os.Stat(p); err == nil {
					add(p)
				}
			}
			mockupsDir := filepath.Join(specBase, "mockups")
			if files, err := mockup.ListFiles(mockupsDir); err == nil {
				for _, f := range files {
					add(filepath.Join(mockupsDir, filepath.FromSlash(f)))
				}
			}
		}
		if sid := s.SessionID(); sid != "" {
			key := sha256.Sum256([]byte(sid))
			planPath := filepath.Join(storage.PlansDir(repoDir), fmt.Sprintf("session-%x", key[:16]), "plan.md")
			if _, err := os.Stat(planPath); err == nil {
				add(planPath)
			}
		}
	}

	if len(paths) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Shared Context From Parent Session\n")
	b.WriteString("Read these authoritative spec/plan/mockup files before implementing your slice:\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "- %s\n", p)
	}
	return b.String()
}

// spawnSubAgent creates a sub-agent (or durable child session) with the given
// mode, depth tracking, optional preserved git worktree, and Plan-mode approval.
func (s *Session) spawnSubAgent(ctx context.Context, norm agentcontracts.Normalized, mode engagent.SubAgentMode, depth int) (outcome subAgentOutcome, runErr error) {
	if depth >= engagent.MaxAgentDepth {
		return subAgentOutcome{}, fmt.Errorf("max agent depth %d exceeded", engagent.MaxAgentDepth)
	}

	persona, err := s.resolvePersona(ctx, norm.Persona)
	if err != nil {
		return subAgentOutcome{}, err
	}
	if persona.Close != nil {
		defer func() { runErr = errors.Join(runErr, persona.Close()) }()
	}
	maxTurns := engagent.DefaultTurnsForMode(mode)
	if mode == engagent.SubAgentExplore && norm.Thoroughness != "" {
		maxTurns = engagent.ThoroughnessTurns(engagent.ExploreThoroughness(norm.Thoroughness))
	}

	wantsWrite := !persona.ReadOnly && !engagent.IsReadOnlyMode(mode) && norm.CapabilityMode != agentcontracts.CapReadOnly
	parentMode := s.WorkMode()
	parentReadOnly := parentMode == WorkModeReview
	if parentMode == WorkModePlan && wantsWrite {
		// Default write-capable children spun off from Plan mode into their
		// own isolated worktree so the parent's planning tree stays clean.
		if norm.Isolation == agentcontracts.IsoNone && norm.CWD == "" && norm.ResumeFrom == "" {
			norm.Isolation = agentcontracts.IsoWorktree
		}
		if err := s.approvePlanChildSpawn(ctx, norm); err != nil {
			return subAgentOutcome{}, err
		}
	} else if parentMode == WorkModePlan {
		parentReadOnly = true
	}

	model := s.resolveSubAgentModel(mode)
	if norm.Model != "" {
		model = norm.Model
	}
	registry := s.resolveSubAgentTools(mode)
	if norm.Persona != "" || mode == engagent.SubAgentGeneral {
		registry = persona.filter(registry)
	}

	// Emit agent.preset.selected when the model is resolved based on
	// the sub-agent mode preset (DSH agent.preset.selected seam).
	if j := s.Persistence().Journal(); j != nil {
		if persona.Preset != "" {
			j.AppendAgentPresetSelected(persona.Preset)
		} else if norm.Model == "" {
			j.AppendAgentPresetSelected(string(mode))
		}
	}

	// Capability mode can further restrict tools beyond profile defaults.
	switch norm.CapabilityMode {
	case agentcontracts.CapReadWrite:
		registry = registry.Filter([]string{"Glob", "Grep", "Read", "LS", "Write", "Edit", "MultiEdit"})
	case agentcontracts.CapExecute, agentcontracts.CapReadOnly:
		registry = registry.Filter(engagent.ExploreTools)
	}
	if persona.ReadOnly || parentReadOnly {
		registry = registry.Filter(engagent.ExploreTools)
	}

	subPromptCtx := prompts.PromptContext{
		MaxTurns: maxTurns,
		Task:     norm.Prompt,
	}
	subSystemPrompt, err := prompts.BuildSubAgentPrompt(subPromptCtx)
	if err != nil {
		subSystemPrompt = s.Persistence().System()
	}
	if mode == engagent.SubAgentPlan {
		subSystemPrompt = planSystemPrefix + "\n\n" + subSystemPrompt
	}

	if norm.Persona != "" {
		if base := s.operatorPrompt(); base != nil {
			subSystemPrompt = *base + "\n\n" + subSystemPrompt
		}
	}
	// Exploring needs no rules for changes.
	if text := s.projectInstructions(); mode != engagent.SubAgentExplore && !strings.Contains(subSystemPrompt, text) {
		subSystemPrompt += "\n\n" + text
	}
	if norm.Persona != "" {
		subSystemPrompt += "\n\n" + persona.Prompt
	}
	sub, err := s.subSession(model, subSystemPrompt, registry, persona)
	if err != nil {
		return subAgentOutcome{}, err
	}
	sub.agentDepth = depth + 1

	childID := generateChildSessionID()
	var priorSession *session.Session
	if norm.ResumeFrom != "" {
		if session.ValidateID(norm.ResumeFrom) == nil {
			childID = norm.ResumeFrom
		}
		if loaded, loadErr := session.Load(norm.ResumeFrom); loadErr == nil && loaded != nil {
			priorSession = loaded
		}
	}
	sub.SetPersistID(childID)
	outcome.childSessionID = childID

	if norm.Persona != "" {
		sub.SetFixedSystemPrompt(subSystemPrompt)
	}
	// Attribute the child's usage-ledger records to this helper identity
	// (per-helper cost reporting); the mission id was inherited in SubSession.
	// The canonical quota project key propagates too (the spawn site may
	// move the child into an isolated worktree, where WorkingDir()-keying
	// would fragment the parent project's quota). WorktreePath is not
	// propagated: the child's worktree differs from the parent's.
	parentAttrib := s.usageAttribution()
	sub.SetUsageAttribution(UsageAttribution{
		SubagentID:      childID,
		MissionID:       parentAttrib.MissionID,
		QuotaProjectKey: parentAttrib.QuotaProjectKey,
	})
	sub.PermSvc().SetPermissionFn(s.PermSvc().PermissionFn())
	// Explore/plan: hard read-only bash allowlist (in addition to tool filter).
	if persona.ReadOnly || parentReadOnly || (s.Tools().ReadOnlyBash() && !(parentMode == WorkModePlan && wantsWrite)) || engagent.IsReadOnlyMode(mode) || norm.CapabilityMode == agentcontracts.CapReadOnly {
		sub.Tools().SetReadOnlyBash(true)
	}
	// A child receives an independent snapshot of the parent's policy. This
	// prevents parent mutations from changing an in-flight child and prevents
	// child defaults from silently widening the parent's permissions.
	sub.PermSvc().ApplyPolicySnapshot(s.PermSvc().PolicySnapshot())
	if sbErr := configureChildSandbox(s, sub, norm.Sandbox); sbErr != nil {
		return outcome, sbErr
	}
	// Classifier seam is a shared service (not snapshot state): propagate it
	// explicitly. Subagents run with a deny-all prompt below, so mark them
	// unattended — a missing seam then denies fail-closed instead of
	// surfacing a prompt nobody can answer.
	if seam, allowDangerous, _, enabled := s.PermSvc().ClassifierAutoConfig(); enabled && seam != nil {
		sub.PermSvc().ConfigureClassifierAuto(seam, allowDangerous, true)
	}
	s.perms.mu.RLock()
	sub.PermSvc().SetExtChain(s.perms.extChain)
	s.perms.mu.RUnlock()
	// DSH 2.4: Pin child approval policy to never (deny interactive asks deterministically).
	sub.PermSvc().SetAskUserFn(func(question string) (string, error) {
		return "", fmt.Errorf("subagent cannot prompt user for interactive input")
	})
	sub.SetPermissionFn(func(req safety.PermissionRequest) {
		if req.Response != nil {
			req.Response <- false
		}
	})
	if s.LifecycleSvc() != nil {
		sub.life.limits = s.LifecycleSvc().Limits().Child(maxTurns)
	}

	var (
		wtPath       string
		wtBranch     string
		wtKept       bool
		cleanup      func()
		streamRan    bool
		keepWorktree = wantsWrite
	)
	if norm.KeepWorktree != nil {
		keepWorktree = *norm.KeepWorktree
	}

	workDir := norm.CWD
	if workDir != "" {
		workDir, err = tool.ChildDirectory(ctx, s.WorkingDir(), s.PermSvc().AllowedDirs(), workDir)
		if err != nil {
			return subAgentOutcome{}, err
		}
	} else if priorSession != nil && priorSession.CWD != "" && norm.Isolation == agentcontracts.IsoNone {
		// Resuming a persisted child session continues inside its preserved worktree/CWD.
		if info, statErr := os.Stat(priorSession.CWD); statErr == nil && info.IsDir() {
			workDir = priorSession.CWD
			wtPath = priorSession.CWD
			wtKept = true
		}
	}
	if norm.Isolation == agentcontracts.IsoWorktree {
		repoDir := s.WorkingDir()
		var wdErr error
		if repoDir == "" {
			repoDir, wdErr = os.Getwd()
		}
		if wdErr != nil {
			return subAgentOutcome{}, fmt.Errorf("worktree isolation: resolve cwd: %w", wdErr)
		}
		branchReq := norm.Branch
		if branchReq == "" {
			branchReq = defaultChildBranchName(norm.Description)
		}
		path, branchName, cu, createErr := gitworktree.CreateWithBranch(ctx, repoDir, branchReq)
		if createErr != nil {
			return subAgentOutcome{}, fmt.Errorf("worktree isolation: %w", createErr)
		}
		wtPath = path
		wtBranch = branchName
		cleanup = cu
		workDir = path
		if keepWorktree {
			wtKept = true
		}
		_, _ = workspace.RunWorktreeSetupHook(ctx, repoDir, wtPath, workspace.SetupOptions{})
	}
	defer func() {
		if cleanup != nil && (!keepWorktree || !streamRan) {
			cleanup()
		}
	}()
	if workDir != "" {
		sub.Tools().SetWorkingDir(workDir)
		sub.SetAllowedDirs([]string{workDir})
	}

	prompt := norm.Prompt
	if repoMapSec := buildChildRepoMapSection(workDir, norm.ContextFiles); repoMapSec != "" {
		prompt = repoMapSec + "\n" + prompt
	}
	if ctxSec := s.buildChildContextSection(norm.ContextFiles); ctxSec != "" {
		prompt = ctxSec + "\n" + prompt
	}
	if workDir != "" {
		if wtBranch != "" {
			prompt = fmt.Sprintf("Working directory: %s (git branch: %s)\n\n%s", workDir, wtBranch, prompt)
		} else {
			prompt = fmt.Sprintf("Working directory: %s\n\n%s", workDir, prompt)
		}
	}
	if priorSession != nil {
		if restoreErr := sub.RestoreConversation(session.ToRuntimeMessages(priorSession.Messages), priorSession.Events); restoreErr != nil {
			for _, m := range priorSession.Messages {
				sub.Persistence().AddMessage(m.Role, m.Content)
			}
		}
	} else if norm.ResumeFrom != "" {
		prompt = fmt.Sprintf("Resume prior subagent %s.\n\n%s", norm.ResumeFrom, prompt)
	}
	if j := s.Persistence().Journal(); j != nil {
		j.AppendSubagentDescriptorFull(eventlog.SubagentDescriptorFact{
			Name:          string(norm.SubagentType),
			Agent:         string(mode),
			Depth:         depth,
			Mode:          "child-session",
			Provider:      "reflect",
			Label:         toolsafety.TruncateToUTF8Boundary(norm.Prompt, 200),
			AgentProvider: sub.Provider(),
			AgentModel:    sub.Model(),
		})
	}
	sub.AddUser(prompt)

	// Propagate parent agent spawn so nested agents work, and share bg manager.
	sub.Tools().SetAgentSpawnFn(func(ctx context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
		return sub.spawnSubAgentRequest(ctx, req, depth+1)
	})
	if bm := s.ensureBackgroundManager(); bm != nil && sub.Tools() != nil {
		sub.Tools().WithBackgroundManager(bm)
	}

	streamRan = true
	ch, err := sub.Stream(ctx)
	if err != nil {
		return subAgentOutcome{
			childSessionID: childID,
			worktreePath:   wtPath,
			worktreeBranch: wtBranch,
			worktreeKept:   wtKept,
		}, err
	}

	var b strings.Builder
	var streamErr error
	var incomplete error
	for ev := range ch {
		switch ev.Type {
		case "content":
			b.WriteString(ev.Content)
		case "error":
			streamErr = errors.New(ev.Content)
		case "done":
			// The parent model judges the partial output, so tell it.
			if incomplete = ev.Incomplete(); incomplete != nil {
				fmt.Fprintf(&b, "\n\n[Sub-agent %s]", incomplete)
			}
		}
	}
	if streamErr == nil {
		streamErr = ctx.Err()
	}

	parentID := strings.TrimSpace(norm.ParentSession)
	if parentID == "" {
		parentID = s.SessionID()
	}
	if parentID == "" && priorSession != nil {
		parentID = priorSession.ParentSessionID
	}
	shouldPersist := s.evalStateDir == "" && (parentID != "" || norm.ResumeFrom != "" || wtKept)
	if norm.PersistSession != nil {
		shouldPersist = *norm.PersistSession
	}
	if shouldPersist {
		label := norm.Description
		if label == "" && priorSession != nil && priorSession.Name != "" {
			label = priorSession.Name
		}
		if label == "" {
			label = toolsafety.TruncateToUTF8Boundary(norm.Prompt, 60)
		}
		branchSummary := label
		if wtBranch != "" {
			branchSummary = fmt.Sprintf("%s [branch: %s]", label, wtBranch)
		} else if priorSession != nil && priorSession.BranchSummary != "" {
			branchSummary = priorSession.BranchSummary
		}
		createdAt := time.Now().UTC()
		if priorSession != nil && !priorSession.CreatedAt.IsZero() {
			createdAt = priorSession.CreatedAt
		}
		childWorkMode := string(WorkModeAct)
		if persona.ReadOnly || parentReadOnly || engagent.IsReadOnlyMode(mode) || norm.CapabilityMode == agentcontracts.CapReadOnly {
			childWorkMode = string(WorkModeReview)
		}
		saveCWD := workDir
		if saveCWD == "" {
			saveCWD = sub.WorkingDir()
		}
		record := &session.Session{
			ID:              childID,
			ParentSessionID: parentID,
			DelegationDepth: depth + 1,
			Model:           sub.Model(),
			Provider:        sub.Provider(),
			Agent:           norm.Persona,
			WorkMode:        childWorkMode,
			CWD:             saveCWD,
			Name:            label,
			BranchSummary:   branchSummary,
			Messages:        session.FromRuntimeMessages(sub.RawMessages()),
			CreatedAt:       createdAt,
			UpdatedAt:       time.Now().UTC(),
		}
		_ = session.Save(record)
	}

	return subAgentOutcome{
		output:         b.String(),
		incomplete:     incomplete,
		childSessionID: childID,
		worktreePath:   wtPath,
		worktreeBranch: wtBranch,
		worktreeKept:   wtKept,
	}, streamErr
}

const planSystemPrefix = "You are a planning sub-agent. Produce an ordered, actionable plan. " +
	"Do not modify files. Prefer research tools (Read, Grep, Glob, LS) and only use Bash for read-only inspection."

func (s *Session) resolveSubAgentModel(mode engagent.SubAgentMode) string {
	provider, current := s.ChatLLM().Provider(), s.ChatLLM().Model()
	cascade := s.LifecycleSvc().Cascade()
	if cascade == nil {
		return current
	}
	switch mode {
	case engagent.SubAgentExplore:
		return cascade.SelectModel("summarize", provider, current, cascade.RolesFor(provider, current).Explorer)
	case engagent.SubAgentPlan:
		return cascade.SelectModel("planning", provider, current, cascade.RolesFor(provider, current).Planner)
	case engagent.SubAgentGeneral:
		return cascade.SelectModel("implement", provider, current, "")
	default:
		return current
	}
}

func (s *Session) resolveSubAgentTools(mode engagent.SubAgentMode) *tool.Registry {
	registry := s.Tools().Registry()
	switch mode {
	case engagent.SubAgentExplore:
		return registry.Filter(engagent.ExploreTools)
	case engagent.SubAgentPlan:
		return registry.Filter(engagent.PlanTools)
	default:
		return registry
	}
}

func buildChildRepoMapSection(workDir string, contextFiles []string) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	rendered, err := ctxrepomap.RepoMapRoots([]string{workDir}, contextFiles, 500)
	if err != nil {
		return ""
	}
	trimmed := strings.TrimSpace(rendered)
	if trimmed == "" {
		return ""
	}
	return "<repo-map>\n" + trimmed + "\n</repo-map>\n"
}

// (Former truncateSummary byte-cut helper migrated to
// toolsafety.TruncateToUTF8Boundary at its two call sites — improve8-batch-d
// Item 1; the helper had no other callers or tests.)
