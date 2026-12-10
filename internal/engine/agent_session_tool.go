package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"

	engagent "github.com/GrayCodeAI/reflect/internal/engine/agent"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/prompts"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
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

	out, wtPath, err := s.spawnSubAgent(ctx, norm, mode, depth)
	res := agentcontracts.SpawnResult{
		SubagentType: string(norm.SubagentType),
		DurationMs:   time.Since(start).Milliseconds(),
		Output:       out,
		Summary:      toolsafety.TruncateToUTF8Boundary(out, 200),
		WorktreePath: wtPath,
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

// spawnSubAgent creates a sub-agent with the given mode and depth tracking.
// Returns (output, worktreePath, error).
func (s *Session) spawnSubAgent(ctx context.Context, norm agentcontracts.Normalized, mode engagent.SubAgentMode, depth int) (output string, worktree string, runErr error) {
	if depth >= engagent.MaxAgentDepth {
		return "", "", fmt.Errorf("max agent depth %d exceeded", engagent.MaxAgentDepth)
	}

	persona, err := s.resolvePersona(ctx, norm.Persona)
	if err != nil {
		return "", "", err
	}
	if persona.Close != nil {
		defer func() { runErr = errors.Join(runErr, persona.Close()) }()
	}
	maxTurns := engagent.DefaultTurnsForMode(mode)
	if mode == engagent.SubAgentExplore && norm.Thoroughness != "" {
		maxTurns = engagent.ThoroughnessTurns(engagent.ExploreThoroughness(norm.Thoroughness))
	}

	model := s.resolveSubAgentModel(mode)
	if norm.Model != "" {
		model = norm.Model
	}
	registry := s.resolveSubAgentTools(mode)
	parentReadOnly := s.WorkMode() == WorkModePlan || s.WorkMode() == WorkModeReview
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
		subSystemPrompt += "\n\n" + persona.Prompt
	}
	sub, err := s.subSession(model, subSystemPrompt, registry, persona)
	if err != nil {
		return "", "", err
	}
	sub.agentDepth = depth + 1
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
		SubagentID:      string(norm.SubagentType),
		MissionID:       parentAttrib.MissionID,
		QuotaProjectKey: parentAttrib.QuotaProjectKey,
	})
	sub.PermSvc().SetPermissionFn(s.PermSvc().PermissionFn())
	// Explore/plan: hard read-only bash allowlist (in addition to tool filter).
	if persona.ReadOnly || parentReadOnly || s.Tools().ReadOnlyBash() || engagent.IsReadOnlyMode(mode) || norm.CapabilityMode == agentcontracts.CapReadOnly {
		sub.Tools().SetReadOnlyBash(true)
	}
	// A child receives an independent snapshot of the parent's policy. This
	// prevents parent mutations from changing an in-flight child and prevents
	// child defaults from silently widening the parent's permissions.
	sub.PermSvc().ApplyPolicySnapshot(s.PermSvc().PolicySnapshot())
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
		wtPath  string
		cleanup func()
	)
	workDir := norm.CWD
	if workDir != "" {
		workDir, err = tool.ChildDirectory(ctx, s.WorkingDir(), s.PermSvc().AllowedDirs(), workDir)
		if err != nil {
			return "", "", err
		}
	}
	if norm.Isolation == agentcontracts.IsoWorktree {
		repoDir := s.WorkingDir()
		var wdErr error
		if repoDir == "" {
			repoDir, wdErr = os.Getwd()
		}
		if wdErr != nil {
			return "", "", fmt.Errorf("worktree isolation: resolve cwd: %w", wdErr)
		}
		path, cu, createErr := gitworktree.Create(ctx, repoDir, "")
		if createErr != nil {
			return "", "", fmt.Errorf("worktree isolation: %w", createErr)
		}
		wtPath = path
		cleanup = cu
		workDir = path
	}
	if cleanup != nil {
		defer cleanup()
	}
	if workDir != "" {
		sub.Tools().SetWorkingDir(workDir)
		sub.SetAllowedDirs([]string{workDir})
	}

	prompt := norm.Prompt
	if workDir != "" {
		prompt = fmt.Sprintf("Working directory: %s\n\n%s", workDir, prompt)
	}
	if norm.ResumeFrom != "" {
		if priorSession, loadErr := session.Load(norm.ResumeFrom); loadErr == nil && priorSession != nil {
			for _, m := range priorSession.Messages {
				sub.Persistence().AddMessage(m.Role, m.Content)
			}
		} else {
			prompt = fmt.Sprintf("Resume prior subagent %s.\n\n%s", norm.ResumeFrom, prompt)
		}
	}
	if j := s.Persistence().Journal(); j != nil {
		j.AppendSubagentDescriptorFull(eventlog.SubagentDescriptorFact{
			Name:          string(norm.SubagentType),
			Agent:         string(mode),
			Depth:         depth,
			Mode:          "one-shot",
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

	ch, err := sub.Stream(ctx)
	if err != nil {
		return "", wtPath, err
	}

	var b strings.Builder
	var streamErr error
	for ev := range ch {
		switch ev.Type {
		case "content":
			b.WriteString(ev.Content)
		case "error":
			streamErr = errors.New(ev.Content)
		}
	}
	return b.String(), wtPath, streamErr
}

const planSystemPrefix = "You are a planning sub-agent. Produce an ordered, actionable plan. " +
	"Do not modify files. Prefer research tools (Read, Grep, Glob, LS) and only use Bash for read-only inspection."

func (s *Session) resolveSubAgentModel(mode engagent.SubAgentMode) string {
	current := s.ChatLLM().Model()
	if s.LifecycleSvc().Cascade() == nil {
		return current
	}
	switch mode {
	case engagent.SubAgentExplore:
		return s.LifecycleSvc().Cascade().SelectModel("summarize", current, s.LifecycleSvc().Cascade().Roles.Explorer)
	case engagent.SubAgentPlan:
		return s.LifecycleSvc().Cascade().SelectModel("planning", current, s.LifecycleSvc().Cascade().Roles.Planner)
	case engagent.SubAgentGeneral:
		return s.LifecycleSvc().Cascade().SelectModel("implement", current, "")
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

// (Former truncateSummary byte-cut helper migrated to
// toolsafety.TruncateToUTF8Boundary at its two call sites — improve8-batch-d
// Item 1; the helper had no other callers or tests.)
