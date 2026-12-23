package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/engine/control"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/smartrouting"
	"github.com/GrayCodeAI/reflect/internal/types"

	relayengine "github.com/GrayCodeAI/relay/engine"

	"github.com/GrayCodeAI/reflect/internal/automemory"
	"github.com/GrayCodeAI/reflect/internal/engine/branching"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/guardrail"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/prompt"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"

	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

// turnContext carries the per-turn, pre-compute values that buildTurnOptions
// assembles into a ChatOptions. Extracting it keeps agentLoop readable and
// gives the prompt-assembly logic a single home (H3).
type turnContext struct {
	ctx         context.Context
	turn        int
	activeModel string
	maxTok      int
	smallTalk   bool
	noTools     bool
	lastUserMsg string
	taskType    string
}

// fillToolCallIDs gives a new id to each call that has none or one that is
// taken. Some models omit ids or reuse them in every answer, but hosts and
// providers match a result to its call by the id.
func (s *Session) fillToolCallIDs(calls []types.ToolCall) {
	if len(calls) == 0 {
		return
	}
	taken := map[string]bool{"": true}
	for _, msg := range s.Persistence().RawMessagesView() {
		for _, call := range msg.ToolUse {
			taken[call.ID] = true
		}
	}
	for i := range calls {
		if taken[calls[i].ID] {
			calls[i].ID = rand.Text()[:9] // Mistral takes exactly 9 letters and digits
		}
		taken[calls[i].ID] = true
	}
}

// buildTurnOptions assembles the ChatOptions for a single agentic turn: base
// system prompt (tiered for small-talk), ephemeral injections (beliefs, memory
// nudge, smart skills, spec stage, work mode), promoted tools, and the active
// model. Kept side-effect free except for PromoteForIntent (a cache warm) so it
// can be reasoned about and tested in isolation from the LLM call + stream
// consumption that follow it in agentLoop.
func (s *Session) buildTurnOptions(tc turnContext) types.ChatOptions {
	activeModel := tc.activeModel
	maxTok := tc.maxTok
	smallTalk := tc.smallTalk
	lastUserMsg := tc.lastUserMsg

	baseSystem := s.Persistence().System()
	if smallTalk {
		// Keep this path free of workspace/memory/workflow nudges as well as
		// schemas. Those instructions can turn a greeting into repository work.
		// Omit tool choice along with tools: strict gateways reject even
		// "none" when no tool definitions are supplied.
		system := prompt.System()
		if fixed := s.operatorPrompt(); fixed != nil {
			system = *fixed
		}
		return s.ChatLLM().BuildOptions(system, activeModel, maxTok, nil)
	}
	baseOpts := s.ChatLLM().BuildOptions(baseSystem, activeModel, maxTok, nil)
	opts := baseOpts
	// Inject beliefs as ephemeral context (not persisted to s.Persistence().System())
	if s.LifecycleSvc().Beliefs() != nil && s.LifecycleSvc().Beliefs().Size() > 0 {
		if summary := s.LifecycleSvc().Beliefs().FormatForPrompt(); summary != "" {
			opts.System += "\n\n## Agent Beliefs\n" + summary
		}
	}
	// Conversation arc: durable goals/decisions/milestones/phase, injected
	// ephemerally. Byte-stable, so unchanged arcs don't churn the prompt cache.
	if s.Arc() != nil && !s.Arc().IsEmpty() {
		if sum := s.Arc().Summary(); sum != "" {
			opts.System += "\n\n## Conversation Arc\n" + sum
		}
	}
	// Activity nudge: remind agent to persist learnings if idle. Injected
	// ephemerally (not persisted) so it never accumulates across turns.
	if s.MemorySvc().Activity() != nil {
		if nudge := s.MemorySvc().Activity().NudgeMessage(); nudge != "" {
			opts.System += "\n\n" + nudge
		}
	}
	// Skills L0 (P1-7/G22): names + descriptions for every available
	// skill are ALWAYS in prompt context, bounded by the L0 token
	// budget (omissions are stated in the listing). Full bodies (L1)
	// load via the Skill tool; references/ files (L2) load on demand
	// via Skill ref. Previously only context-matched skills were
	// listed, so the model could not discover unmatched skills.
	smartSkills := s.LifecycleSvc().SmartSkills()
	if len(smartSkills) > 0 {
		if skillsPrompt, _ := plugin.FormatSkillsCompactBudgeted(smartSkills, plugin.DefaultSkillsL0TokenBudget); skillsPrompt != "" {
			opts.System += "\n\n" + skillsPrompt
		}
	}
	// Bounded auto-memory index (P1-7/G19): when the memory tool is
	// enabled, the small index is injected at session start; topic
	// bodies load on demand via the Memory tool. An over-budget index
	// surfaces an explicit consolidation notice instead of a silently
	// truncated index.
	if automemory.IsEnabled() {
		memStore := automemory.NewStore("")
		if idx, err := memStore.LoadForPrompt(); err != nil {
			opts.System += "\n\n## Memory Index\n" +
				"[Memory index is over its token/line budget and was not injected (" + err.Error() + "). " +
				"Consolidate with the Memory tool (remove/patch) or /memory edit.]"
		} else if idx != "" {
			opts.System += "\n\n## Memory Index\n" + idx +
				"\nTopic files listed above load on demand via the Memory tool (action=get)."
		}
	}
	// Spec stage: steer the model through Interview -> Proposal -> Specify/Design ->
	// Plan -> Tasks and an explicit approval handoff before any changes. Ephemeral
	// (not persisted to s.Persistence().System()) so it disappears once reset.
	specStage := s.PermSvc().SpecStage()
	if specStage != safety.SpecStageNone && specStage != safety.SpecStageImplementing {
		slug := s.PermSvc().SpecSlug()
		opts.System += specStageSystemPrompt
		// Inject project constitution as governing principles
		if constitution := constitutionForPrompt(slug); constitution != "" {
			opts.System += constitution
		}
		if interview := specInterviewForPrompt(slug); interview != "" {
			opts.System += interview
		}
		if learnings := specLearningsForPrompt(slug); learnings != "" {
			opts.System += learnings
		}
		if mockups := specMockupsForPrompt(slug); mockups != "" {
			opts.System += mockups
		}
		// Inject user's spec configuration (language, framework, etc.)
		// as context so the model writes specs that match preferences.
		if cfgPrompt := specConfigForPrompt(); cfgPrompt != "" {
			opts.System += cfgPrompt
		}
	} else if specStage == safety.SpecStageImplementing {
		slug := s.PermSvc().SpecSlug()
		curPhase, totalPhases := s.PermSvc().SpecPhaseProgress()
		if buildCtx := specImplementingContextPrompt(slug, curPhase, totalPhases); buildCtx != "" {
			opts.System += buildCtx
		}
		if learnings := specLearningsForPrompt(slug); learnings != "" {
			opts.System += learnings
		}
		if mockups := specMockupsForPrompt(slug); mockups != "" {
			opts.System += mockups
		}
	}
	// Work mode (plan/act/review) — ephemeral product control plane.
	if addon := s.workModeSystemAddon(); addon != "" {
		opts.System += "\n\n" + addon
	}
	if s.timeCtx != nil {
		if tNote := s.timeCtx.PrepareStep(max(1, tc.turn), 1, time.Now()); tNote != "" {
			opts.System += "\n\n## Time Context\n" + tNote
		}
	}
	if s.tmuxCtx != nil && tc.turn >= 1 {
		if tmuxNote := s.tmuxCtx.PrepareTurn(tc.ctx, tc.turn, time.Now()); tmuxNote != "" {
			opts.System += "\n\n## Tmux Context\n" + tmuxNote
		}
	}
	if lastUserMsg != "" {
		cwd := ""
		if s.Tools() != nil {
			cwd = s.Tools().WorkingDir()
		}
		if refNote := ResolveSessionReferences(lastUserMsg, SessionReferenceConfig{
			AllowedCWD:      cwd,
			SelfSessionID:   s.SessionID(),
			RequireSameWork: cwd != "",
		}); refNote != "" {
			opts.System += "\n\n" + refNote
		}
	}
	if !tc.noTools && s.Tools() != nil && s.Tools().Registry() != nil {
		// Promote active spec-workflow tools when /spec is active so lazy
		// visibility does not hide Proposal, Design, Specify, etc.
		if specStage != safety.SpecStageNone {
			for _, name := range specWorkflowModelTools {
				s.Tools().Registry().PromoteModelTool(name)
			}
		}
		// Promote only the small set of registered tools that match the
		// current request. This keeps the default schema compact while
		// making URL, verification, git, and code-intelligence requests
		// discoverable without requiring the model to guess ToolSearch.
		if lastUserMsg != "" {
			s.Tools().Registry().PromoteForIntent(lastUserMsg)
		}
		opts.Tools = s.Tools().Registry().RelayTools()
	}
	if !tc.smallTalk && !tc.noTools && tc.lastUserMsg != "" {
		s.applyAmbiguityAndCAPA(&opts, tc.lastUserMsg)
	}
	return opts
}

// Stream runs the agentic loop: LLM → tool_use → execute → loop.
func (s *Session) Stream(ctx context.Context) (<-chan StreamEvent, error) {
	fileHooks := s.hookBridge.FileHooks()
	if s.evalStateDir != "" {
		ctx = hooks.WithRegistry(ctx, hooks.NewRegistry())
		fileHooks = nil
	}
	s.mu.Lock()
	ctx = hooks.WithAdditionalHooks(ctx, append(slices.Clone(s.pluginHooks), fileHooks...))
	s.harnessStarted = true
	driver, err := s.harness.driver, s.harnessErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if driver == nil {
		driver = agentDriver
	}
	ch := make(chan StreamEvent, 64)
	go func() {
		defer close(ch)
		driver(ctx, s, ch)
	}()
	return ch, nil
}

// answerMessage is an answer of the model for the transcript. Neither its text
// nor its thinking is empty: some APIs refuse that.
func answerMessage(text, thinking string, calls []types.ToolCall) types.RelayMessage {
	if text == "" {
		text = " "
	}
	if strings.TrimSpace(thinking) == "" {
		thinking = " "
	}
	return types.RelayMessage{Role: "assistant", Content: text, Thinking: thinking, ToolUse: calls}
}

// beforeInlineCalls cuts text where the model starts to write tool calls into it.
func beforeInlineCalls(text string) string {
	for _, mark := range []string{"<|tool_calls_section_begin|>", "<tool_call>"} {
		text, _, _ = strings.Cut(text, mark)
	}
	return text
}

func (s *Session) runTurnLoop(ctx context.Context, ch chan<- StreamEvent, allowTools bool) {
	// emit sends an event to the consumer, but abandons the send (instead of
	// blocking forever) if the context is already done — e.g. the consumer
	// exited early after an error. This bounds the agentLoop goroutine and
	// prevents leaks on the post-stream bare sends below.
	interrupted := false
	emit := func(ev StreamEvent) {
		if ev.Type == "error" && ctx.Err() != nil {
			interrupted = true // the failure only follows from it
			return
		}
		select {
		case ch <- ev:
		case <-ctx.Done():
			interrupted = interrupted || ev.Type == "done"
		}
	}
	// A turn interrupted halfway says so, or hosts take it for finished. This
	// is deferred first to run last: a host may use the session again as soon
	// as it hears that the turn is over.
	defer func() {
		if !interrupted {
			return
		}
		_, reason := interruption(ctx)
		select {
		case ch <- StreamEvent{Type: "done", StopReason: reason}:
		case <-time.After(time.Second): // nobody reads any more
		}
	}()
	// A sub-agent started in the background outlives its tool call but not the
	// run: nothing reads its answer afterwards.
	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	sessionStart := time.Now()
	// Each Stream handles a new user request, including all of its model/tool
	// iterations. Earlier requests must not consume this request's allowance.
	// The tracker retains session spending and its configured limits.
	if limits := s.LifecycleSvc().Limits(); limits != nil && ctx.Err() == nil {
		limits.BeginRequest()
	}
	prompt := lastPrompt(s.Persistence().RawMessagesView())
	s.mu.Lock()
	s.runPrompt = prompt
	s.mu.Unlock()
	if ub := s.usageBudgetIfSet(); ub != nil && ctx.Err() == nil {
		ub.BeginRun()
	}
	// P1-4: fresh agent patch set + shadow baseline per turn; opt-in
	// auto-ship (default off) runs when this loop returns.
	if s.tools != nil {
		s.tools.beginHunkTurn(ctx)
		defer s.tools.maybeAutoShip(ctx)
	}

	// Start session-level trace span, tagged with the real session id
	// (the start timestamp travels under its own session.start_unix_nano
	// tag inside StartSessionSpan, never as the id).
	var sessionSpan *oteltrace.Span
	if s.TracerValue() != nil {
		ctx, sessionSpan = oteltrace.StartSessionSpan(ctx, s.TracerValue(), s.SessionID())
		defer oteltrace.EndSpanWithError(sessionSpan, nil)
	}

	// Lifecycle and memory bookkeeping consume immutable service snapshots,
	// keeping the agent loop independent of backend-specific state.
	defer func() {
		success := ctx.Err() == nil
		if !success {
			// Interrupted mid-turn (Esc/cancel): drop any dangling partial
			// assistant tool_use or orphaned tool_result so the transcript
			// stays valid for the next provider call.
			s.Persistence().TrimIncompleteTurn()
		}
		messages := s.Persistence().Messages()
		s.LifecycleSvc().Finalize(ctx, messages, success, time.Since(sessionStart), s.CostValue().TotalUSD())
		s.MemorySvc().Finalize(messages, success)
	}()

	// Session start hook
	if j := s.Persistence().Journal(); j != nil {
		j.AppendHookInvoked(string(hooks.EventSessionStart))
	}
	hooks.ExecuteAsync(ctx, hooks.EventSessionStart, map[string]interface{}{
		"provider": s.ChatLLM().Provider(),
		"model":    s.ChatLLM().Model(),
	})

	// Self-improvement: inject learned guidelines and skills from prior sessions
	if s.LifecycleSvc().Lifecycle() != nil && len(s.Persistence().RawMessages()) > 0 {
		lastMsg := s.Persistence().RawMessages()[len(s.Persistence().RawMessages())-1].Content
		if learnedCtx := s.LifecycleSvc().StartContext(ctx, lastMsg); learnedCtx != "" {
			s.AppendSystemContext(learnedCtx)
		}
	}

	// Inject remembered context through the memory service boundary.
	if len(s.Persistence().RawMessages()) > 0 {
		lastMsg := s.Persistence().RawMessages()[len(s.Persistence().RawMessages())-1].Content
		if remembered := s.MemorySvc().RecallContext(ctx, lastMsg, 2000); remembered != "" {
			s.AppendSystemContext(remembered)
		}
	}

	// Few-shot learning: inject relevant examples from past successful sessions
	if s.LifecycleSvc().FewShotStore() != nil && len(s.Persistence().RawMessages()) > 0 {
		lastMsg := s.Persistence().RawMessages()[len(s.Persistence().RawMessages())-1].Content
		if fewShotCtx := s.LifecycleSvc().FewShotStore().FormatForPrompt(lastMsg); fewShotCtx != "" {
			s.AppendSystemContext(fewShotCtx)
		}
	}

	// Adaptive prompt: inject user preferences learned from corrections
	if s.LifecycleSvc().AdaptivePrompt() != nil {
		if prefs := s.LifecycleSvc().AdaptivePrompt().FormatForPrompt(); prefs != "" {
			s.AppendSystemContext(prefs)
		}
	}

	// Agents accumulator: inject learnings from previous sessions
	if s.LifecycleSvc().AgentsAccum() != nil {
		if learnings := s.LifecycleSvc().AgentsAccum().ForPrompt(5); learnings != "" {
			s.AppendSystemContext(learnings)
		}
	}

	// Auto-skill: load smart skills once at session start for per-turn matching
	s.LifecycleSvc().LoadSmartSkills(s.WorkingDir())

	recoveryCount := 0
	turnCount := 0
	// Provider retry/turn limits restart with each user prompt. Journal turn
	// numbers continue across the persisted conversation, including cold resume.
	journal := s.Persistence().Journal()
	journalTurn := 0
	if journal != nil {
		starts := journal.OfType(eventlog.TurnStart)
		if len(starts) > 0 {
			if last, ok := starts[len(starts)-1].Data.(eventlog.BoundaryFact); ok {
				journalTurn = last.Turn
			}
		}
	}
	openBoundary := false
	closeBoundary := func(reason string) {
		if openBoundary {
			if wc := s.WorkspaceChanges(); wc != nil {
				_ = wc.EndTurn(ctx, journalTurn)
			}
			journal.AppendStepEnd(journalTurn, 1)
			journal.AppendTurnEnd(journalTurn, reason)
			openBoundary = false
		}
	}
	defer closeBoundary("interrupted")
	toolTurns := 0 // turns that used tools (for skill distillation)
	var toolsUsedSet map[string]bool
	var filesModifiedSet map[string]bool
	// Bounded post-edit verification (P1-5): one cycle per user request.
	// verifyDirty is set by edit tool batches and stays set across a
	// fix-needed recheck until verification passes or a cap concludes it.
	var verifyCycle *verifyloop.Cycle
	verifyDirty := false
	verifyRuns := 0
	wrote := false // whether a tool that can change files was called
	// Explicit session budgets own token limits. Re-reading conversation
	// history across turns must not impose an unrelated lifetime ceiling.
	snowball := branching.NewSnowballDetector(0)
	loopDet := control.NewLoopDetector(10, control.DoomLoopThreshold) // 10-step window, 3 repeats = doom loop

	for {
		// Close the boundary of the previous turn before evaluating whether to
		// start another. Doing this first keeps the guard-condition exit path
		// from leaving the prior turn unclosed.
		closeBoundary("completed")
		if !s.checkGuardConditions(ctx, ch, turnCount, snowball, loopDet) {
			return
		}
		s.EnsureSkillCatalogStatement()
		turnCount++

		if journal != nil {
			journalTurn++
			journal.AppendTurnStart(journalTurn)
			journal.AppendStepStart(journalTurn, 1)
			openBoundary = true
			if wc := s.WorkspaceChanges(); wc != nil && s.Tools() != nil {
				wc.BeginTurn(ctx, journalTurn, s.Tools().WorkingDir())
			}
		}

		if s.LifecycleSvc().Limits() != nil {
			s.LifecycleSvc().Limits().RecordTurn()
		}

		// Belief maintenance: prune stale beliefs (injected at query time below)
		if s.LifecycleSvc().Beliefs() != nil && s.LifecycleSvc().Beliefs().Size() > 0 {
			s.LifecycleSvc().Beliefs().Prune(turnCount)
		}
		// Context governor: collapse → micro/smart/truncate (settings threshold %).
		tokensBefore := token.EstimateTokens(s.Persistence().RawMessages())
		if s.WillCompactBeforeTurn() {
			emit(StreamEvent{Type: "compact_start"})
		}
		if compactStrategy, didCompact := s.ManageContextBeforeTurn(ctx); didCompact {
			tokensAfter := token.EstimateTokens(s.Persistence().RawMessages())
			s.Logger().Info("context compacted", map[string]interface{}{
				"strategy": compactStrategy,
				"messages": len(s.Persistence().RawMessages()),
			})
			emit(StreamEvent{
				Type:         "compact",
				Content:      compactStrategy,
				TokensBefore: tokensBefore,
				TokensAfter:  tokensAfter,
			})
		}

		// Integration pipeline: pre-query (intent, tools, budget, injection scan, cache)
		if s.LifecycleSvc().Pipeline() != nil {
			lastUserMsg := ""
			for i := len(s.Persistence().RawMessages()) - 1; i >= 0; i-- {
				if s.Persistence().RawMessages()[i].Role == "user" && len(s.Persistence().RawMessages()[i].ToolResults) == 0 {
					lastUserMsg = s.Persistence().RawMessages()[i].Content
					break
				}
			}
			preResult := s.LifecycleSvc().Pipeline().PreQuery(s.Persistence().RawMessages(), lastUserMsg)
			if preResult != nil {
				// Cache hit: short-circuit the LLM call
				if preResult.CacheHit && preResult.CachedResponse != "" {
					emit(StreamEvent{Type: "content", Content: preResult.CachedResponse})
					s.Persistence().AppendAssistantJournaled(types.RelayMessage{Role: "assistant", Content: preResult.CachedResponse})
					emit(StreamEvent{Type: "done", StopReason: StopEndTurn})
					return
				}
				if preResult.InjectionRisk != nil && preResult.InjectionRisk.IsRisky {
					if preResult.InjectionRisk.RiskLevel == "high" {
						emit(StreamEvent{Type: "error", Content: "High-risk prompt injection detected. Message blocked."})
						return
					}
					s.Logger().Warn("injection risk detected", map[string]interface{}{
						"level": preResult.InjectionRisk.RiskLevel,
					})
				}
				// Apply adaptive system prompt if generated
				if preResult.SystemPrompt != "" && s.operatorPrompt() == nil {
					s.Persistence().SetSystem(preResult.SystemPrompt)
				}
			}
		}

		// Guardrail input scope (P1-2): named host middleware over the
		// user's prompt, once per turn, before any model call. A tripwire
		// aborts the turn with a typed error event; it is not fed to the
		// model. Empty chain = zero-cost pass-through.
		if turnCount == 1 && s.Tools() != nil {
			if gr := s.Tools().Guardrails(); !gr.Empty() {
				lastUser := ""
				for i := len(s.Persistence().RawMessages()) - 1; i >= 0; i-- {
					if s.Persistence().RawMessages()[i].Role == "user" && len(s.Persistence().RawMessages()[i].ToolResults) == 0 {
						lastUser = s.Persistence().RawMessages()[i].Content
						break
					}
				}
				if lastUser != "" {
					if tripErr := gr.RunInput(ctx, lastUser); tripErr != nil {
						emit(StreamEvent{Type: "error", Content: tripErr.Error()})
						return
					}
				}
			}
		}

		// Pre-query hook
		if j := s.Persistence().Journal(); j != nil {
			j.AppendHookInvoked(string(hooks.EventPreQuery))
		}
		preErr := hooks.Execute(ctx, hooks.EventPreQuery, map[string]interface{}{
			"provider": s.ChatLLM().Provider(),
			"model":    s.ChatLLM().Model(),
			"messages": len(s.Persistence().RawMessages()),
		})
		if j := s.Persistence().Journal(); j != nil {
			hookErr := ""
			if preErr != nil {
				hookErr = preErr.Error()
			}
			j.AppendHookResult(string(hooks.EventPreQuery), hookErr)
		}

		s.Logger().Info("stream query", map[string]interface{}{
			"provider": s.ChatLLM().Provider(),
			"model":    s.ChatLLM().Model(),
			"messages": len(s.Persistence().RawMessages()),
		})

		// Dynamic max_tokens based on task type and recent tool patterns
		taskType := classifyPromptForBudget(s.Persistence().RawMessages())
		contextSize := s.ContextWindowSize()
		maxTok := token.DynamicMaxTokens(s.Persistence().RawMessages(), contextSize, taskType)

		// Model cascade: select optimal model for this request
		activeModel := strings.TrimSpace(s.ChatLLM().Model())
		if activeModel == "" {
			activeModel = strings.TrimSpace(s.ChatLLM().Model())
		}
		userMsg := ""
		for i := len(s.Persistence().RawMessages()) - 1; i >= 0; i-- {
			if s.Persistence().RawMessages()[i].Role == "user" {
				userMsg = s.Persistence().RawMessages()[i].Content
				break
			}
		}
		if s.LifecycleSvc().Cascade() != nil && s.LifecycleSvc().Cascade().Enabled {
			activeModel = s.LifecycleSvc().Cascade().SelectModel(userMsg, activeModel, "")
		}
		// Smart routing: cheap simple model for trivial turns, strong otherwise.
		if sr := s.LifecycleSvc().SmartRouting(); sr != nil && sr.Enabled {
			d := smartrouting.Route(smartrouting.Input{
				UserText:   userMsg,
				HasNonText: false,
				TurnNumber: turnCount,
			}, *sr)
			if d.Model != "" {
				activeModel = d.Model
			}
		}
		if strings.TrimSpace(activeModel) == "" {
			emit(StreamEvent{Type: "error", Content: "no model selected — open /config → Models and pick one"})
			return
		}

		// Recall and refresh memories before every LLM call through the
		// memory service boundary.
		if len(s.Persistence().RawMessages()) > 0 {
			lastMsg := s.Persistence().RawMessages()[len(s.Persistence().RawMessages())-1].Content
			recall := func() string {
				return s.MemorySvc().RecallContext(ctx, lastMsg, 3000)
			}
			if incrementalContextEnabled() {
				if s.incremental == nil {
					if mi, err := newMemoryIncremental(recall); err == nil {
						s.incremental = mi
					}
				}
				if s.incremental != nil {
					if content, changed := s.incremental.prepare(); changed && content != "" {
						s.ReplaceSystemContextSection("## Relevant Memories\n", content)
					}
					goto memoryDone
				}
			}
			if remembered := recall(); remembered != "" {
				s.ReplaceSystemContextSection("## Relevant Memories\n", remembered)
			}
		}
	memoryDone:

		// Payload tiering: classify the latest user request once per turn.
		// Conversational turns get a minimal system prompt and no tool
		// schemas; anything resembling work keeps the full prompt and the
		// promoted tool surface. This keeps simple turns cheap on slow
		// (local/remote) models without starving real requests of tools.
		lastUserMsg := ""
		for i := len(s.Persistence().RawMessages()) - 1; i >= 0; i-- {
			m := s.Persistence().RawMessages()[i]
			if m.Role == "user" && len(m.ToolResults) == 0 {
				lastUserMsg = m.Content
				break
			}
		}
		smallTalk := isSmallTalkPrompt(lastUserMsg)

		// Assemble the per-turn ChatOptions (system prompt tiering, ephemeral
		// injections, promoted tools) via the extracted helper so agentLoop
		// stays focused on the LLM call + stream consumption that follow.
		opts := s.buildTurnOptions(turnContext{
			ctx:         ctx,
			turn:        turnCount,
			activeModel: activeModel,
			maxTok:      maxTok,
			smallTalk:   smallTalk,
			noTools:     !allowTools,
			lastUserMsg: lastUserMsg,
			taskType:    taskType,
		})

		// Count actual input tokens for precise budget tracking
		inputTokens := 0
		for _, msg := range s.Persistence().RawMessages() {
			inputTokens += token.CountTokensFast(msg.Content)
			for _, tr := range msg.ToolResults {
				inputTokens += token.CountTokensFast(tr.Content)
			}
		}
		inputTokens += token.CountTokensFast(s.Persistence().System())
		inputTokens += relayengine.EstimateToolsTokens(opts.Tools)
		s.Logger().Info("token count", map[string]interface{}{"input_tokens": inputTokens, "model": s.ChatLLM().Model()})

		// Cost warning for expensive calls
		inPrice, outPrice := cost.ModelPricing(s.ChatLLM().Model())
		estCost := float64(inputTokens)*inPrice/1_000_000 + float64(maxTok)*outPrice/1_000_000
		if estCost > 0.50 {
			emit(StreamEvent{Type: "blast_radius", Content: fmt.Sprintf("%s This request will use ~%d tokens (~$%.2f). Continue? The agent will proceed automatically.", icons.Alert(), inputTokens+maxTok, estCost)})
		}

		// Trace: start agent loop span for this turn
		var loopSpan *oteltrace.Span
		if s.TracerValue() != nil {
			ctx, loopSpan = oteltrace.StartAgentLoopSpan(ctx, s.TracerValue(), s.SessionID(), s.ChatLLM().Provider(), activeModel, len(s.Persistence().RawMessages()))
		}
		// turnCostUSD accumulates every recordStreamUsage delta recorded
		// against this iteration's span (streaming partials, the done
		// event, and the fallbacks below) so turn.end carries the turn's
		// total spend. The stream-retry reset below deliberately does
		// not clear it: a failed attempt's spend was really incurred.
		turnCostUSD := 0.0

		// Issue the LLM call via the ChatService. The service handles
		// rate limit, retry, and emergency compact internally; the
		// api.requests counter is incremented inside ChatService.Stream.
		// Reflect records product-level latency; provider health and circuit
		// breaking are owned by Relay's routed transport.
		apiStart := time.Now()
		if cpErr := checkpointPersistence(ctx, s.Persistence()); cpErr != nil {
			if loopSpan != nil {
				oteltrace.EndSpanWithError(loopSpan, cpErr)
			}
			s.Logger().Error("checkpoint before stream failed", map[string]interface{}{
				"error": cpErr.Error(),
			})
			emit(StreamEvent{Type: "error", Content: cpErr.Error()})
			return
		}
		managesResilience := clientManagesResilience(s.ChatLLM().Client())
		result, err := s.ChatLLM().Stream(ctx, s.Persistence().RawMessages(), opts)
		if err != nil && s.tryImageOffloadRecovery(ctx, err, false) {
			result, err = s.ChatLLM().Stream(ctx, s.Persistence().RawMessages(), opts)
		}
		apiDuration := time.Since(apiStart)
		s.Metrics().Timer("api.latency").Record(apiDuration)
		s.Metrics().Timer("api.last_latency").Record(apiDuration)

		if err != nil {
			// End trace span with error
			if loopSpan != nil {
				oteltrace.EndSpanWithError(loopSpan, err)
			}
			errMsg := formatStreamErrorChain(err)
			s.Logger().Error("stream error", map[string]interface{}{
				"error": errMsg,
			})
			emit(StreamEvent{Type: "error", Content: errMsg})
			return
		}

		var textContent strings.Builder
		var thinkingContent strings.Builder
		var toolCalls []types.ToolCall
		var stopReason string
		var spent *types.RelayUsage // on this answer, nil while the provider reports nothing
		var usageLedger streamUsageLedger
		resolvedProvider := strings.TrimSpace(s.ChatLLM().Provider())
		resolvedModel := strings.TrimSpace(activeModel)
		bill := func(requests ...*types.RelayUsage) {
			out := ch
			if ctx.Err() != nil && cap(ch)-len(ch) < 8 {
				out = nil // the reader may be gone
			}
			for _, request := range requests {
				spent = addUsage(spent, request)
				turnCostUSD += s.recordStreamUsage(out, request, resolvedProvider, resolvedModel, taskType, apiStart, false)
			}
		}
		// endUnfinished saves an answer that breaks off, and what it has cost. The
		// user has read it, so the model and a resumed session have to know it too.
		endUnfinished := func() {
			bill(usageLedger.rest()...)
			if text := beforeInlineCalls(textContent.String()); strings.TrimSpace(text) != "" {
				s.Persistence().AppendAssistantJournaled(answerMessage(text, thinkingContent.String(), nil))
			}
		}

		// Compatibility clients retain Reflect's historical stream retry and
		// reasoning-only recovery. Relay facade clients already normalize and
		// recover provider streams, so Reflect must consume their result exactly once.
		const maxStreamRetries = 2
		var streamErr error
		var sawThinking bool
		for streamAttempt := 0; streamAttempt <= maxStreamRetries; streamAttempt++ {
			streamErr = nil
			sawThinking = false
			// Emit stream block-start lifecycle event (DSH block-start seam).
			if j := s.Persistence().Journal(); j != nil {
				j.AppendStreamBlockStart(journalTurn, 1)
			}
		eventLoop:
			for {
				select {
				case <-ctx.Done():
					result.Close()
					interrupted = true
					endUnfinished()
					return
				case ev, ok := <-result.Events:
					if !ok {
						break eventLoop
					}
					switch ev.Type {
					case "route_selected", "route_changed":
						bill(usageLedger.rest()...) // by the provider that failed
						var changed bool
						resolvedProvider, resolvedModel, changed = updateResolvedRoute(resolvedProvider, resolvedModel, ev.Route)
						if changed {
							s.Logger().Info("engine route selected", map[string]interface{}{
								"provider": resolvedProvider,
								"model":    resolvedModel,
							})
						}
						if loopSpan != nil {
							loopSpan.SetTag("provider", resolvedProvider)
							loopSpan.SetTag("model", resolvedModel)
						}
					case "content":
						textContent.WriteString(ev.Content)
						if j := s.Persistence().Journal(); j != nil {
							j.AppendAssistantChunk(journalTurn, 1, ev.Content)
						}
						ch <- StreamEvent{Type: "content", Content: ev.Content}
					case "thinking":
						if strings.TrimSpace(ev.Thinking) != "" {
							sawThinking = true
							thinkingContent.WriteString(ev.Thinking)
							if j := s.Persistence().Journal(); j != nil {
								j.AppendAssistantThinkingChunk(journalTurn, 1, ev.Thinking)
							}
						}
						ch <- StreamEvent{Type: "thinking", Content: ev.Thinking}
					case "tool_call":
						if ev.ToolCall != nil {
							toolCalls = append(toolCalls, *ev.ToolCall)
							// Emit incremental tool-call delta (DSH tool-call-delta seam).
							if j := s.Persistence().Journal(); j != nil {
								var deltaArgs string
								if raw, ok := ev.ToolCall.Arguments["arguments"]; ok {
									if str, ok := raw.(string); ok {
										deltaArgs = str
									}
								}
								j.AppendToolCallDelta(journalTurn, 1, ev.ToolCall.Name, deltaArgs)
							}
						}
					case "usage":
						bill(usageLedger.add(ev.Usage, false)...)
					case "error":
						streamErr = fmt.Errorf("%s", ev.Error)
						if isRetryableStreamError(streamErr) {
							break // break switch, will check in outer loop
						}
						emit(StreamEvent{Type: "error", Content: ev.Error})
						result.Close()
						endUnfinished()
						return
					case "done":
						if ev.StopReason != "" {
							stopReason = ev.StopReason
						}
						bill(usageLedger.add(ev.Usage, true)...)
					}
				}
			}
			result.Close()
			bill(usageLedger.rest()...)

			thinkingOnly := streamErr == nil && textContent.Len() == 0 && len(toolCalls) == 0 && sawThinking
			if thinkingOnly && !managesResilience {
				if resp, chatErr := s.ChatLLM().Chat(ctx, s.Persistence().RawMessages(), opts); chatErr == nil && resp != nil && strings.TrimSpace(resp.Content) != "" {
					resolvedProvider, resolvedModel, _ = updateResolvedRoute(resolvedProvider, resolvedModel, resp.Route)
					content := resp.Content
					textContent.WriteString(content)
					ch <- StreamEvent{Type: "content", Content: content}
					if len(resp.ToolCalls) > 0 {
						toolCalls = append(toolCalls, resp.ToolCalls...)
					}
					if resp.FinishReason != "" {
						stopReason = resp.FinishReason
					}
					bill(resp.Usage)
					streamErr = nil
					break
				}
				emit(StreamEvent{Type: "error", Content: "The model produced internal reasoning but no reply."})
				result.Close()
				return
			}

			shouldRetry := !managesResilience && streamErr != nil && isRetryableStreamError(streamErr)
			if !shouldRetry {
				break
			}
			if streamAttempt >= maxStreamRetries {
				break
			}
			retryReason := "transient stream error"
			s.Logger().Warn("stream retry", map[string]interface{}{
				"attempt": streamAttempt + 1,
				"reason":  retryReason,
				"error":   streamErr.Error(),
			})
			// Emit llm.retry / llm.retry.started lifecycle events (DSH seam).
			if j := s.Persistence().Journal(); j != nil {
				j.AppendLLMRetry(streamAttempt+1, retryReason)
				j.AppendLLMRetryStarted(streamAttempt+1, retryReason)
			}
			retryTimer := time.NewTimer(streamRetryDelay(streamErr, streamAttempt))
			select {
			case <-retryTimer.C:
			case <-ctx.Done():
				retryTimer.Stop()
				emit(StreamEvent{Type: "error", Content: "stream retry cancelled: " + ctx.Err().Error()})
				result.Close()
				endUnfinished()
				return
			}

			// Notify consumer to discard previously streamed content for this turn.
			emit(StreamEvent{Type: "retry", Content: fmt.Sprintf("retrying after %s (attempt %d)", retryReason, streamAttempt+2)})

			// Re-open the stream for retry. We bypass the ChatService
			// here on purpose: ChatService.Stream has its own retry
			// loop, and stacking that on top of this secondary
			// stream-error retry would double-retry network blips.
			// The session agent loop owns this layer.
			result, err = s.ChatLLM().Client().StreamChatContinue(ctx, s.Persistence().RawMessages(), opts, types.DefaultContinuationConfig())
			if err != nil {
				emit(StreamEvent{Type: "error", Content: formatStreamErrorChain(err)})
				return
			}
			// Reset accumulated state for the retry
			textContent.Reset()
			thinkingContent.Reset()
			toolCalls = nil
			stopReason = ""
			spent = nil
			usageLedger = streamUsageLedger{}
			streamErr = nil
		}
		// Emit stream block-end + finish lifecycle events (DSH block-end/finish seam).
		if j := s.Persistence().Journal(); j != nil {
			j.AppendStreamBlockEnd(journalTurn, 1)
			j.AppendStreamFinish(journalTurn, 1, stopReason)
		}
		if streamErr != nil {
			emit(StreamEvent{Type: "error", Content: formatStreamErrorChain(streamErr)})
			endUnfinished()
			return
		}

		// Providers like OpenCode Go often omit stream usage; estimate so billing footer updates.
		if spent == nil && (textContent.Len() > 0 || len(toolCalls) > 0) {
			completionEst := estimateStreamCompletionTokens(textContent.String(), toolCalls)
			if inputTokens > 0 || completionEst > 0 {
				spent = &types.RelayUsage{
					PromptTokens:     inputTokens,
					CompletionTokens: completionEst,
				}
				turnCostUSD += s.recordStreamUsage(ch, spent, resolvedProvider, resolvedModel, taskType, apiStart, true)
			}
		}

		// Snowball detector: record usage after each API response
		if spent != nil {
			progress := 0.5
			if len(toolCalls) > 0 {
				progress = 1.0
			}
			snowball.RecordTurn(spent.PromptTokens+spent.CompletionTokens, progress)
			// Emit request.context: durable model route metadata at the
			// request boundary (DSH seam — provider, model, context window).
			if j := s.Persistence().Journal(); j != nil {
				j.AppendRequestContext(resolvedProvider, resolvedModel, s.ContextWindowSize())
			}
			s.recordRelayOperationObservation(
				resolvedProvider,
				resolvedModel,
				stopReason,
				textContent.String(),
				len(toolCalls),
				spent,
			)
		}

		// Budget enforcement
		limits := s.LifecycleSvc().Limits()
		// Sync the tracker's cost accounting with the session's authoritative
		// cost accumulator so LimitTracker.IsExceeded() (checked every turn by
		// checkGuardConditions) enforces the same budget as this explicit check.
		limits.SetCostUSD(s.CostValue().TotalUSD())
		if limits.MaxBudgetUSD() > 0 && s.CostValue().TotalUSD() >= limits.MaxBudgetUSD() {
			endUnfinished()
			notice := fmt.Sprintf("\n\nBudget limit reached ($%.2f spent of $%.2f).", s.CostValue().TotalUSD(), limits.MaxBudgetUSD())
			if limits.Unpriced() {
				notice += " The amount is an estimate, because a model has no listed price."
			}
			emit(StreamEvent{Type: "content", Content: notice})
			emit(StreamEvent{Type: "done", StopReason: StopUsageLimit})
			return
		}

		// P1-11 UsageLimits: record this request's Relay-reported tokens and
		// absolute spend against the host ceilings. A trip here stops the
		// run before this step's tool batch executes, carrying the partial
		// result (assistant text so far) in a typed error. No-op when no
		// hard UsageLimits are configured.
		if ub := s.usageBudgetIfSet(); ub != nil {
			if err := ub.RecordRequest(usageTotalTokens(spent), s.CostValue().TotalUSD(), textContent.String()); err != nil {
				endUnfinished()
				s.emitUsageLimitExceeded(ch, err)
				return
			}
		}

		// Check for inline tool calls in text (some providers embed tool calls in
		// text): Moonshot/kimi <|tool_calls_section_begin|> or Hermes/Nous
		// <tool_call> (Qwen and most OpenAI-compatible local models).
		if len(toolCalls) == 0 && beforeInlineCalls(textContent.String()) != textContent.String() {
			cleanText, engineCalls := gateway.ParseInlineToolCalls(textContent.String())
			inlineCalls := engineCalls
			if len(inlineCalls) > 0 {
				textContent.Reset()
				textContent.WriteString(cleanText)
				for _, call := range inlineCalls {
					call.ID = "" // the parser counts from zero in each answer
					toolCalls = append(toolCalls, call)
				}
			}
		}
		s.fillToolCallIDs(toolCalls)
		// Tool-free turns are authoritative even if a provider emits unsolicited
		// tool calls. Do not inspect the repository or render tool activity just
		// because a model returned tools that were not offered for this turn.
		if (smallTalk || !allowTools) && len(toolCalls) > 0 {
			toolCalls = nil
			if strings.TrimSpace(textContent.String()) == "" {
				reply := "I'm Reflect, developed by GrayCodeAI. How can I help?"
				if !allowTools {
					reply = "This chat profile has tool calls disabled."
				}
				textContent.WriteString(reply)
				emit(StreamEvent{Type: "content", Content: reply})
			}
		}

		// Cap tool calls per step
		const maxToolCallsPerStep = 32
		if len(toolCalls) > maxToolCallsPerStep {
			excess := toolCalls[maxToolCallsPerStep:]
			toolCalls = toolCalls[:maxToolCallsPerStep]
			for _, tc := range excess {
				emit(StreamEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, ToolState: ToolStateFailed, Content: "Error: too many tool calls in one step (max 32). Retry with fewer calls."})
			}
		}

		// Post-query hook
		if j := s.Persistence().Journal(); j != nil {
			j.AppendHookInvoked(string(hooks.EventPostQuery))
		}
		hooks.ExecuteAsync(ctx, hooks.EventPostQuery, map[string]interface{}{
			"provider": resolvedProvider,
			"model":    resolvedModel,
			"content":  textContent.String(),
			"tools":    len(toolCalls),
		})

		// End agent loop trace span for this turn. Token counts and the
		// accumulated cost delta (counts/amounts only, never content)
		// tag the span so the turn.end host event emitted by
		// EndSpanWithError carries them.
		if loopSpan != nil {
			loopSpan.SetTag("tools", fmt.Sprintf("%d", len(toolCalls)))
			if spent != nil {
				loopSpan.SetTag("prompt_tokens", fmt.Sprintf("%d", spent.PromptTokens))
				loopSpan.SetTag("completion_tokens", fmt.Sprintf("%d", spent.CompletionTokens))
				loopSpan.SetTag("cached_tokens", fmt.Sprintf("%d", spent.CacheReadTokens))
			}
			if turnCostUSD > 0 {
				loopSpan.SetTag("cost_usd", strconv.FormatFloat(turnCostUSD, 'f', -1, 64))
			}
			oteltrace.EndSpanWithError(loopSpan, nil)
		}

		// Compatibility-only max_tokens recovery. Relay's engine facade owns
		// continuation and exposes one normalized stream to Reflect. Legacy clients
		// retain the historical synthetic turn so injected integrations do not
		// change behavior while they migrate to the facade.
		if allowTools && !managesResilience && finalStopReason(stopReason) == StopMaxTokens && len(toolCalls) == 0 && recoveryCount < maxRecoveryRetries {
			recoveryCount++
			s.Persistence().AppendAssistantJournaled(answerMessage(textContent.String(), thinkingContent.String(), nil))
			s.Persistence().AppendUserJournaled(types.RelayMessage{Role: "user", Content: "Continue from where you left off."})
			continue
		}

		// No tool calls — done, unless bounded post-edit verification
		// (opt-in auto_lint/auto_test) has failing checks to feed back.
		// On FixNeeded the assistant text is persisted, the failures are
		// appended as the next user message, and the loop continues so the
		// model fixes them; verifyDirty stays set so the following
		// end-of-turn re-runs verification even without another tracked
		// edit. Caps exhausted conclude the cycle with a summary instead
		// of looping forever.
		doneReason := finalStopReason(stopReason)
		if len(toolCalls) == 0 && allowTools && !smallTalk && verifyDirty && s.verifyLoopEnabled() && ctx.Err() == nil {
			if verifyCycle == nil {
				verifyCycle = s.newVerifyCycle()
			}
			// A project's checks can take minutes: say which ones run.
			verifyRuns++
			verifyID := fmt.Sprintf("auto-verify-%d", verifyRuns)
			if commands := verifyCycle.Commands(); commands != "" {
				emit(StreamEvent{Type: "tool_use", ToolName: "AutoVerify", ToolID: verifyID, Content: commands})
			}
			outcome, round := s.postEditVerify(ctx, &verifyCycle)
			if ctx.Err() != nil {
				outcome = verifyloop.OutcomeNoChecks // stopped before they could tell anything
			}
			switch outcome {
			case verifyloop.OutcomeFixNeeded:
				feedback := verifyCycle.Feedback(round)
				emit(StreamEvent{Type: "tool_result", ToolName: "AutoVerify", ToolID: verifyID, ToolState: ToolStateFailed, Content: feedback})
				s.Persistence().AppendAssistantJournaled(answerMessage(textContent.String(), thinkingContent.String(), nil))
				s.Persistence().AppendUserJournaled(types.RelayMessage{Role: "user", Content: feedback})
				continue
			case verifyloop.OutcomePassed:
				verifyDirty = false
				emit(StreamEvent{Type: "tool_result", ToolName: "AutoVerify", ToolID: verifyID, ToolState: ToolStateCompleted, Content: verifyCycle.Summary()})
			case verifyloop.OutcomeExhausted:
				verifyDirty = false
				doneReason = StopChecksFailed
				summary := s.verifyExhaustionSummary(ctx, verifyCycle)
				emit(StreamEvent{Type: "tool_result", ToolName: "AutoVerify", ToolID: verifyID, ToolState: ToolStateFailed, Content: summary})
				emit(StreamEvent{Type: "content", Content: "\n\n" + summary})
			case verifyloop.OutcomeNoChecks:
				verifyDirty = false
			}
		}

		// No tool calls — done
		if len(toolCalls) == 0 {
			// This is the end of the stream; close the active boundaries.
			closeBoundary("completed")
			// Integration pipeline: post-response (format, score, redact, cache, learn)
			if s.LifecycleSvc().Pipeline() != nil && textContent.Len() > 0 {
				postResult := s.LifecycleSvc().Pipeline().PostResponse(textContent.String(), s.Persistence().RawMessages())
				if postResult != nil {
					s.recordRedactionObservation(textContent.String(), postResult.SecretMatches, postResult.SecretTypes)
				}
				if postResult != nil && postResult.FormattedResponse != "" {
					textContent.Reset()
					textContent.WriteString(postResult.FormattedResponse)
				}
			}
			if textContent.Len() > 0 {
				s.Persistence().AppendAssistantJournaled(answerMessage(textContent.String(), thinkingContent.String(), nil))
				// Auto-remember corrections and learnings. Best-effort
				// fire-and-forget, bounded so a hung backend cannot leak.
				if s.MemorySvc().Memory() != nil && shouldRemember(textContent.String()) {
					go func(content string) {
						rCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
						defer cancel()
						if err := s.MemorySvc().Memory().Remember(rCtx, content, "assistant_learning"); err != nil {
							slog.Warn("background assistant_learning remember failed", "error", err)
						}
					}(textContent.String())
				}
			}
			emit(StreamEvent{Type: "done", StopReason: doneReason})
			// Integration pipeline: end-session (assess, learn, store experience)
			if s.LifecycleSvc().Pipeline() != nil {
				taskGoal := ""
				for _, m := range s.Persistence().RawMessages() {
					if m.Role == "user" && len(m.ToolResults) == 0 {
						taskGoal = m.Content
						break
					}
				}
				// End-session persistence must complete before the stream closes. A
				// detached goroutine can write after callers tear down their state
				// directory, losing feedback and racing test/process cleanup.
				s.LifecycleSvc().Pipeline().EndSession(context.WithoutCancel(ctx), ctx.Err() == nil, taskGoal)
			}
			// Session end hook
			if j := s.Persistence().Journal(); j != nil {
				j.AppendHookInvoked(string(hooks.EventSessionEnd))
			}
			hooks.ExecuteAsync(context.WithoutCancel(ctx), hooks.EventSessionEnd, map[string]interface{}{
				"provider": s.ChatLLM().Provider(),
				"model":    s.ChatLLM().Model(),
				"messages": len(s.Persistence().RawMessages()),
			})
			// Drain the async hook queue with a bounded wait so post-session
			// observers finish before the process exits; nothing new is
			// scheduled after this point (M19). Timeout guards a hung hook.
			waitCtx, waitCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer waitCancel()
			if err := hooks.WaitAsync(waitCtx); err != nil {
				slog.Warn("session end hooks", "error", err)
			}
			return
		}

		// Execute tools and collect results
		recoveryCount = 0
		if toolsUsedSet == nil {
			toolsUsedSet = map[string]bool{}
			filesModifiedSet = map[string]bool{}
		}
		for _, tc := range toolCalls {
			toolsUsedSet[tc.Name] = true
			cn := canonicalToolName(tc.Name)
			if cn == "Write" || cn == "Edit" {
				if p, ok := pathArgument(tc.Arguments); ok {
					filesModifiedSet[p] = true
				}
			}
			if cn == "Write" || cn == "Edit" || cn == "NotebookEdit" {
				verifyDirty = true
			}
		}
		toolTurns++

		// Backtrack: record decision point when tool calls are pending
		if s.LifecycleSvc().Backtrack() != nil && len(toolCalls) > 0 {
			var toolNames []string
			for _, tc := range toolCalls {
				toolNames = append(toolNames, tc.Name)
			}
			s.LifecycleSvc().Backtrack().RecordDecision(turnCount, strings.Join(toolNames, ", "), nil, s.Persistence().RawMessages())
		}

		// Emit command.run events for Bash tool calls before execution (DSH
		// command.run seam), then command.done after results return.
		// Also emit code.dispatch.start for code-execution Bash commands
		// (python, node, go run, etc.) — DSH code.dispatch.start seam.
		if j := s.Persistence().Journal(); j != nil {
			for _, tc := range toolCalls {
				cn := canonicalToolName(tc.Name)
				if cn == "Bash" {
					cmd := extractBashCommand(tc.Arguments)
					j.AppendCommandRun(cmd)
					if lang := detectCodeLanguage(cmd); lang != "" {
						j.AppendToolCodeDispatchStart(lang)
					}
				}
				if cn == "RunCode" {
					j.AppendToolCodeDispatchStart("wasm")
				}
				if cn == "WebSearch" {
					j.AppendWebDeepSeekSearch(extractWebSearchQuery(tc.Arguments))
				}
			}
		}

		if journal != nil {
			for _, call := range toolCalls {
				journal.Append(eventlog.ToolWorkflowStart, eventlog.ToolWorkflowBounds{Turn: journalTurn, CallID: call.ID, Tool: call.Name})
			}
		}
		var writeNames []string
		for _, tc := range toolCalls {
			if !tool.IsReadOnly(tc.Name) {
				writeNames = append(writeNames, tc.Name)
			}
		}
		if len(writeNames) > 0 && !wrote {
			wrote = true
			s.Tools().snapshotBeforeWrite(ctx, strings.Join(writeNames, ", "))
		}
		call := answerMessage(textContent.String(), thinkingContent.String(), toolCalls)
		// If the process dies while a tool runs, the call must not be unknown.
		s.Persistence().logUnsaved(call)
		results := s.Tools().ExecuteAll(tool.WithRunContext(ctx, background), toolCalls, ch, turnCount, textContent.String())
		if journal != nil {
			for _, result := range results {
				journal.Append(eventlog.ToolWorkflowEnd, eventlog.ToolWorkflowBounds{Turn: journalTurn, CallID: result.tc.ID, Tool: result.tc.Name, Status: string(result.state)})
			}
		}

		// Emit command.done events for Bash tool calls after execution (DSH
		// command.done seam). command.run fires before execution; command.done
		// fires after all tools complete.
		if j := s.Persistence().Journal(); j != nil {
			for _, r := range results {
				if canonicalToolName(r.tc.Name) == "Bash" {
					cmd := extractBashCommand(r.tc.Arguments)
					exitCode := 0
					if r.isErr {
						exitCode = 1
					}
					errMsg := ""
					if r.err != nil {
						errMsg = r.err.Error()
					}
					j.AppendCommandDone(cmd, exitCode, errMsg)
					// Emit code.dispatch (not just start) after execution
					// for code-execution Bash commands — DSH code.dispatch seam.
					if lang := detectCodeLanguage(cmd); lang != "" {
						j.AppendToolCodeDispatch(lang)
					}
				}
				if canonicalToolName(r.tc.Name) == "RunCode" {
					j.AppendToolCodeDispatch("wasm")
				}
			}
		}

		// Emit todo.write events for TodoWrite tool calls (DSH todo.write seam).
		if j := s.Persistence().Journal(); j != nil {
			for _, tc := range toolCalls {
				if canonicalToolName(tc.Name) == "TodoWrite" {
					items := extractTodoWriteItems(tc.Arguments)
					if len(items) > 0 {
						j.AppendTodoWrite(items)
					}
				}
			}
		}

		// Auto-snapshot after write operations for granular undo
		if s.Tools().Snapshots() != nil && len(writeNames) > 0 {
			// Bound the snapshot so a slow filesystem doesn't leak a
			// goroutine after the session ends.
			go s.Tools().snapshot(context.WithoutCancel(ctx), strings.Join(writeNames, ", "), 30*time.Second)
		}

		// Append assistant message with tool_use blocks
		s.Persistence().appendAssistant(call)
		// Append tool results as proper tool_result messages. Tool output is
		// redacted before it is appended so secrets never reach the model;
		// the user-facing stream events already carried the raw output.
		for _, r := range results {
			resultContent := r.output
			if resultContent == "" {
				resultContent = "(no output)"
			}
			resultContent = s.redactToolResult(resultContent)
			// Network-facing tool output is untrusted: wrap it with an explicit
			// boundary so prompt-injection text is treated as data.
			resultContent = wrapExternalToolResult(r.tc.Name, resultContent)
			msg := types.RelayMessage{
				Role:    "user",
				Content: resultContent,
				ToolResults: []types.ToolResult{{
					ToolUseID: r.tc.ID,
					Content:   resultContent,
					IsError:   r.isErr,
				}},
			}
			// Multi-modal vision: extract data URIs from tool results and attach as images
			if !r.isErr && strings.Contains(resultContent, "data:") && strings.Contains(resultContent, ";base64,") {
				if imgURI := extractDataURI(resultContent); imgURI != "" {
					msg.Images = []string{imgURI}
				}
			}
			s.Persistence().AppendUserJournaled(msg)
		}

		// Guardrail tripwire (tool/output scopes): abort the turn now
		// that tool results are durably appended (transcript stays
		// valid). The typed error surfaces to the host; the model gets
		// no further iteration to route around it.
		for _, r := range results {
			if guardrail.IsTripwire(r.err) {
				emit(StreamEvent{Type: "error", Content: r.err.Error()})
				return
			}
		}

		// --- STEERING: Inject user guidance between tool batches ---
		// Typed lanes (G09): only steer-mode messages splice mid-run;
		// follow-ups stay queued until run end. REFLECT_QUEUE_MODES=0
		// restores the legacy drain-everything behaviour.
		steerCount := 0
		if sq := s.Persistence().Steering(); sq != nil && sq.HasPending() {
			var steering []streaming.SteeringMessage
			if QueueModesEnabled() {
				steering = sq.DrainSteer()
			} else {
				steering = sq.Drain()
			}
			for _, steer := range steering {
				s.Persistence().AppendUserJournaled(types.RelayMessage{
					Role:    "user",
					Content: "[User guidance during execution]: " + steer.Content,
				})
				emit(StreamEvent{Type: "content", Content: "\n[Steering received: " + steer.Content + "]\n"})
				steerCount++
			}
		}
		// Emit agent.inbox.splice when steering messages are spliced into the
		// conversation mid-execution (DSH agent.inbox.splice seam).
		if steerCount > 0 {
			if j := s.Persistence().Journal(); j != nil {
				j.AppendAgentInboxSpliced(steerCount, 0)
			}
		}

		// Loop detection: record this step's tool call signatures
		if len(results) > 0 {
			var ldNames, ldInputs, ldOutputs []string
			for _, r := range results {
				ldNames = append(ldNames, r.tc.Name)
				inputJSON, _ := json.Marshal(r.tc.Arguments)
				ldInputs = append(ldInputs, string(inputJSON))
				ldOutputs = append(ldOutputs, r.output)
			}
			loopDet.RecordStep(ldNames, ldInputs, ldOutputs)
		}

		// Auto-remember: save conversation context and insights to memory after each turn
		if s.MemorySvc().Memory() != nil {
			userMsg := ""
			assistantMsg := ""
			for i := len(s.Persistence().RawMessages()) - 1; i >= 0; i-- {
				m := s.Persistence().RawMessages()[i]
				if m.Role == "assistant" && m.Content != "" && assistantMsg == "" {
					assistantMsg = m.Content
				}
				if m.Role == "user" && len(m.ToolResults) == 0 && userMsg == "" {
					userMsg = m.Content
				}
				if userMsg != "" && assistantMsg != "" {
					break
				}
			}
			if userMsg != "" && assistantMsg != "" {
				condensed := fmt.Sprintf("Q: %s\nA: %s", truncate(userMsg, 200), truncate(assistantMsg, 300))
				if err := s.MemorySvc().Memory().Remember(ctx, condensed, "conversation"); err != nil {
					slog.Warn("conversation remember failed", "error", err)
				}
			}
			// Also save insights if the response has learning signals
			if assistantMsg != "" && shouldRemember(assistantMsg) {
				if err := s.MemorySvc().Memory().Remember(ctx, truncate(assistantMsg, 500), "insight"); err != nil {
					slog.Warn("insight remember failed", "error", err)
				}
			}
		}

		// P1-11 UsageLimits: this step (and its executed tool batch) is now
		// complete. Record step/tool-call usage WITHOUT acting on the
		// returned error here — checkGuardConditions at the top of the next
		// iteration surfaces the typed trip with the partial result, so the
		// final permitted step completes before the run stops.
		if ub := s.usageBudgetIfSet(); ub != nil {
			ub.SetPartial(textContent.String())
			_ = ub.RecordToolCalls(len(results), textContent.String())
			_ = ub.RecordStep(textContent.String())
		}
	}
}

// isSmallTalkPrompt shares the same conservative classification as the
// terminal-context boundary, before environment metadata is added.
func isSmallTalkPrompt(message string) bool {
	return prompt.IsSmallTalk(message)
}

// extractDataURI extracts the first base64 data URI from a string.
// Returns the full data URI (e.g., "data:image/png;base64,...") or empty string.
func extractDataURI(s string) string {
	idx := strings.Index(s, "data:")
	if idx < 0 {
		return ""
	}
	rest := s[idx:]
	endIdx := strings.IndexAny(rest, " \n\t\"'")
	if endIdx < 0 {
		return rest
	}
	return rest[:endIdx]
}

// extractBashCommand pulls the "command" argument from a Bash tool call's
// arguments map, defaulting to empty string when absent or non-string.
func extractBashCommand(args map[string]interface{}) string {
	if args == nil {
		return ""
	}
	if c, ok := args["command"]; ok {
		if s, ok := c.(string); ok {
			return s
		}
	}
	return ""
}

// extractWebSearchQuery pulls the "query" argument from a WebSearch tool call's
// arguments map, defaulting to empty string when absent or non-string.
func extractWebSearchQuery(args map[string]interface{}) string {
	if args == nil {
		return ""
	}
	if q, ok := args["query"]; ok {
		if s, ok := q.(string); ok {
			return s
		}
	}
	return ""
}

// extractTodoWriteItems pulls the "todos" array from a TodoWrite tool call's
// arguments and converts them into eventlog TodoItem values.
func extractTodoWriteItems(args map[string]interface{}) []eventlog.TodoItem {
	if args == nil {
		return nil
	}
	raw, ok := args["todos"]
	if !ok {
		return nil
	}
	arr, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	var items []eventlog.TodoItem
	for _, v := range arr {
		m, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		content, _ := m["content"].(string)
		if content == "" {
			if t, ok := m["task"].(string); ok {
				content = t
			}
		}
		status, _ := m["status"].(string)
		items = append(items, eventlog.TodoItem{Content: content, Status: status})
	}
	return items
}

// detectCodeLanguage inspects a Bash command and returns the script language
// if it looks like a code-execution invocation (e.g. python3, node, go run).
// Returns empty string for non-code commands.
func detectCodeLanguage(cmd string) string {
	if cmd == "" {
		return ""
	}
	// Take only the first shell token to avoid matching comments or strings.
	rest := cmd
	if idx := strings.IndexAny(cmd, " \t"); idx >= 0 {
		rest = cmd[:idx]
	}
	base := strings.TrimSpace(rest)
	// Strip common path prefixes and suffixes.
	if dirIdx := strings.LastIndex(base, "/"); dirIdx >= 0 {
		base = base[dirIdx+1:]
	}
	if strings.HasSuffix(base, ".sh") || strings.HasSuffix(base, ".bash") {
		return "bash"
	}
	switch base {
	case "python", "python3", "python2", "py":
		return "python"
	case "node", "nodejs", "npm", "npx":
		return "javascript"
	case "ruby":
		return "ruby"
	case "go":
		// "go run" / "go test" are code dispatch; plain "go build" is not.
		if strings.Contains(strings.ToLower(cmd), "go run") || strings.Contains(strings.ToLower(cmd), "go test") {
			return "go"
		}
		return ""
	case "perl":
		return "perl"
	case "php":
		return "php"
	case "rustc":
		return "rust"
	case "cargo":
		// Only cargo run/test are code dispatch; cargo build/bench/clippy are not.
		lower := strings.ToLower(cmd)
		if strings.Contains(lower, "run") || strings.Contains(lower, "test") {
			return "rust"
		}
		return ""
	case "javac", "java":
		return "java"
	default:
		return ""
	}
}
