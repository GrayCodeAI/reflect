package engine

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/engine/history"
	"github.com/GrayCodeAI/reflect/internal/engine/workflow"

	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
	"github.com/GrayCodeAI/reflect/internal/engine/validation"

	relayengine "github.com/GrayCodeAI/relay/engine"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/conversationarc"
	"github.com/GrayCodeAI/reflect/internal/deliverables"
	"github.com/GrayCodeAI/reflect/internal/engine/ambiguity"
	"github.com/GrayCodeAI/reflect/internal/engine/planning"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/forge"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/observability/metrics"
	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/prompts"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/resilience/ratelimit"
	"github.com/GrayCodeAI/reflect/internal/schedule"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/snapshot"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// MemoryRecaller abstracts memory recall/remember so engine avoids importing memory directly.
type MemoryRecaller interface {
	Recall(query string, tokenBudget int) (string, error)
	// Remember persists a content+category pair. The ctx lets background
	// callers bound the call so a slow/hung memory backend cannot leak a
	// goroutine (the HarrierBridge path honors it for network cancellation).
	Remember(ctx context.Context, content, category string) error
}

// SnapshotTracker abstracts the snapshot system so engine doesn't import snapshot directly.
type SnapshotTracker interface {
	Track(message string) (string, error)
	TrackCtx(ctx context.Context, message string) (string, error)
}

// Session manages a conversation with an LLM via relay.
// The mu RWMutex protects the remaining session metadata for concurrent
// access. Transcript and system-context state are owned by PersistenceService.
//
// Phases 1-7 of the god-object decomposition (see
// docs/session-decomposition.md) have extracted the 35-collaborator
// god object into 7 cohesive sub-services. Session is now a thin
// orchestrator that delegates to:
//
//	llm            *ChatService        (Phase 1: LLM transport)
//	perms          *PermissionService  (Phase 2: safety/approval)
//	life           *LifecycleService   (Phase 3: self-improvement loop)
//	memory         *MemoryService      (Phase 4: memory layer)
//	persist        *PersistenceService (Phase 5: conversation store)
//	tools          *ToolService        (Phase 6: tool execution)
//
// Session retains only orchestration state and integrations that do not yet
// have a dedicated service. Permission, tool execution, transcript, memory,
// and lifecycle state are owned by the corresponding services below.
type Session struct {
	// Native harness services are selected at boot and owned by this session.
	pluginHooks    []hooks.Hook
	harness        harnessServices
	hostModel      ModelBinding
	harnessStarted bool
	harnessErr     error
	fixedPrompt    *string
	childPersona   ChildPersonaResolver
	agentDepth     int

	mu   sync.RWMutex
	Cost cost.Cost

	// llm is the LLM transport service (Phase 1 extraction). All new
	// code should go through s.llm.* rather than duplicating transport state.
	// Named lowercase (unexported) to avoid colliding with the public
	// Session.Chat() method used by Reflector and SelfReview.
	llm *ChatService
	// perms (Phase 2), life (Phase 3), memory (Phase 4), persist
	// (Phase 5), tools (Phase 6) are the remaining 5 sub-services.
	// All optional; nil is the default and the agent loop preserves
	// its `if s.X != nil` branching.
	perms   *PermissionService
	life    *LifecycleService
	memory  *MemoryService
	persist *PersistenceService
	goals   *planning.GoalTracker // optional goal tracker; emits goal.change lifecycle events
	tools   *ToolService
	// arc is the optional durable conversation-arc sidecar (goals/decisions/
	// milestones/phase) loaded per session. See conversationarc package.
	arc *conversationarc.Arc
	// incremental is the opt-in incremental system-context reconciler for
	// dynamic sections (e.g. memories). Nil unless REFLECT_INCREMENTAL_CONTEXT=1.
	// See incremental.go.
	incremental *memoryIncremental
	// learnFn persists structured lessons produced by failure reflection to a
	// cross-session store (e.g. the chat client's SelfImprover). It is a
	// callback so the engine stays decoupled from storage; nil disables it.
	learnFn func(what, why, lesson, category string)
	// lifecycleHook, when set, is notified of extension lifecycle events
	// ("prompt", "session_end"). Wired by the host (cmd) from the
	// in-process extension runtime; nil in tests and sub-sessions.
	lifecycleHook func(event string)
	// toolHooks registers the host's tool interceptors (extension hooks) on a
	// pipeline and returns a function that removes them; sub-sessions inherit
	// it. removeToolHooks takes this session's own registration back.
	toolHooks       func(*tool.Pipeline) func()
	removeToolHooks func()
	// CAPA clarification memory provider and recorder callbacks.
	clarificationProvider func() []ambiguity.ResolvedPreference
	clarificationRecorder func(question, answer, decision string)
	// usageAttrib carries optional per-helper attribution (subagent/mission
	// identity) stamped onto this session's usage-ledger records; the zero
	// value means the main interactive session. See usage_attribution.go.
	usageAttrib UsageAttribution
	// sec is the session's tamper-evident security event log, opened lazily on
	// the first recorded event (see security_events.go).
	sec *securityLog
	// usage is the optional P1-11 per-run UsageLimits budget (nil = no hard
	// ceilings configured); quota is the optional persisted per-project /
	// per-agent quota store. Both are installed via SetUsageLimits.
	usage *UsageBudget
	quota *QuotaStore
	// evalStateDir scopes an evaluation session's audit and learning artifacts.
	evalStateDir string
	// GLMThinkingEnabled toggles GLM/Z.ai extended reasoning on outgoing requests
	// (applied only when provider is zai_payg or zai_coding). nil leaves the model default.

	// Advanced features
	//
	// Deprecated: most of these have been folded into sub-services;
	// a few remain as legacy fields without a sub-service accessor
	// (LintLoop, TestLoop, FileMentions, Files, Snapshots).
	// For those, keep reading the legacy field — they're
	// populated at session construction and don't have a setter.
	//   Autonomy       -> s.PermSvc().RuntimeState().Autonomy
	//   Plan           -> s.Plan (legacy field; not yet on a sub-service)
	//   Beliefs        -> s.LifecycleSvc().Beliefs()
	//   Backtrack      -> s.LifecycleSvc().Backtrack()
	//   Limits         -> s.LifecycleSvc().Limits()
	//   ConversationGraph -> s.Persistence().Graph()
	//   Sleeptime      -> s.MemorySvc().Sleeptime()
	//   Activity       -> s.MemorySvc().Activity()
	//   SkillDistiller -> s.MemorySvc().SkillDistiller()
	//   AgentsAccum    -> s.LifecycleSvc().AgentsAccum()
	//   FewShotStore   -> s.LifecycleSvc().FewShotStore()
	//   AdaptivePrompt -> s.LifecycleSvc().AdaptivePrompt()
	//   LintLoop       -> legacy field; not yet on a sub-service
	//   TestLoop       -> legacy field; not yet on a sub-service
	//   FileMentions   -> legacy field; not yet on a sub-service
	//   ResponseCache  -> s.LifecycleSvc().ResponseCache()
	//   Pipeline       -> s.LifecycleSvc().Pipeline()
	//   Files          -> legacy field; not yet on Persistence
	//   Steering       -> s.Persistence().Steering()
	//   Snapshots      -> legacy field; not yet on Persistence
	//   Tracer         -> legacy field; oteltrace.NewTracer() for new code
	// Backtrack and limits are owned by LifecycleService.

	// runPrompt is the request the current run works on. Compaction keeps the
	// message word for word.
	runPrompt string
	// lastCompactionMsgDelta captures the message count pruned by the most
	// recent compaction pass, emitted as compaction.prune in recordCompaction.
	// Set by callers that know the before/after bounds (e.g. smartCompact).
	lastCompactionMsgDelta int
	// lastCompactionSummary captures the summary text produced by the most
	// recent LLM-based compaction pass, emitted as compaction.summary.
	lastCompactionSummary string
	// lastCompactionSegment records the verbatim transcript segment file
	// (base name, e.g. segment_0003.md) persisted for the most recent
	// compaction pass. Emitted as a tombstone pointer
	// (CompactionPruneFact.SegmentIDs) by recordCompaction by default;
	// REFLECT_COMPACTION_TOMBSTONE=0 opts out.
	lastCompactionSegment string

	// lastSkillCatalogDigest tracks the most recent skill catalog digest
	// emitted into the transcript (DSH tool-skill catalog digest).
	lastSkillCatalogDigest string

	// scheduleManager coordinates session-log-backed schedule timers.
	scheduleManager *schedule.Manager
	taskBoard       *tool.TaskStore
	taskOwner       *Session

	// promptQueue manages FIFO priority turns and steering turns.
	promptQueue *PromptQueue

	// announcements manages in-session broadcasts and notices.
	announcements *AnnouncementFeed

	// Control plane (product modes) — orthogonal to SpecStage and shellmode.
	workMode WorkMode

	// verifyCfg is the bounded post-edit lint/test verification config
	// (settings auto_lint/auto_test + caps). Zero value = disabled.
	// verifyExec is a test seam; nil means verifyloop.DefaultExec.
	verifyCfg    verifyloop.Config
	verifyExec   verifyloop.ExecFunc
	repeatGuard  *RepeatToolGuard
	fsObserver   *FSObservationTracker
	timeCtx      *TimeContextProvider
	tmuxCtx      *TmuxContextProvider
	timeline     *tool.TimelineStore
	goalDriver   *planning.GoalRoundDriver
	actionCards  *toolsafety.ActionCardStore
	hookBridge   *HookBridgeCoordinator
	forgeTracker *forge.SessionTracker
	titleStarted bool
	presented    []tool.PresentedFileSpec

	pressureMu      sync.Mutex
	pressure        *relayengine.ContextPressureTracker
	pressureSurface int
}

// NewSession creates a conversation session through Relay's engine facade.
func NewSession(provider, model, systemPrompt string, registry *tool.Registry) *Session {
	return NewReflectSession(context.Background(), gateway.Selection{
		Provider: provider,
		Model:    model,
	}, provider, model, systemPrompt, registry)
}

// NewSessionWithClient constructs a session with an explicit LLM client (e.g. deployment router).
func NewSessionWithClient(chat ChatClient, provider, model, systemPrompt string, registry *tool.Registry, deploymentRouting bool) *Session {
	return newSessionWithServices(ModelBinding{Client: chat, Provider: provider, Model: model, DeploymentRouting: deploymentRouting}, systemPrompt, registry, defaultHarnessServices)
}

func newSessionWithServices(host ModelBinding, systemPrompt string, registry *tool.Registry, h harnessServices) *Session {
	binding := h.model(host)
	chat, provider, model, deploymentRouting := binding.Client, binding.Provider, binding.Model, binding.DeploymentRouting
	if provider == "" || model == "" {
		slog.Debug("NewSessionWithClient called with empty provider or model", "provider", provider, "model", model)
	}
	log := logger.Default()
	s := &Session{harness: h, hostModel: host}
	rateLimiter := ratelimit.PerSecond(10)
	s.Cost.SetModel(model)
	s.refreshContextWindowCache()

	// Initialize agents accumulator for project learnings.
	cwd, _ := os.Getwd()
	agentsAccum := prompts.NewAgentsAccumulator(cwd)

	// -----------------------------------------------------------------------
	// Wire the 6 sub-services extracted in Phases 1-6 of the god-object
	// decomposition (see docs/session-decomposition.md). New code should
	// prefer the sub-service getters (s.ChatLLM(), s.PermSvc(), etc.).
	// -----------------------------------------------------------------------
	s.llm = NewChatService(chat, ChatServiceConfig{
		Provider:          provider,
		Model:             model,
		DeploymentRouting: deploymentRouting,
		RateLimiter:       rateLimiter,
		Metrics:           metrics.NewRegistry(),
	})
	s.perms = NewPermissionService(log)
	if registry != nil {
		registered := registry.PrimaryTools()
		known := make([]string, 0, len(registered))
		untrusted := make([]string, 0)
		for _, registeredTool := range registered {
			if registeredTool != nil {
				known = append(known, registeredTool.Name())
				isUntrusted := false
				if external, ok := registeredTool.(tool.UntrustedTool); ok {
					isUntrusted = external.Untrusted()
				}
				if isUntrusted {
					untrusted = append(untrusted, registeredTool.Name())
				}
				if aliased, ok := registeredTool.(tool.AliasedTool); ok {
					known = append(known, aliased.Aliases()...)
					if isUntrusted {
						untrusted = append(untrusted, aliased.Aliases()...)
					}
				}
			}
		}
		s.perms.SetKnownTools(known)
		s.perms.SetUntrustedTools(untrusted)
	}
	s.life = NewLifecycleService(log)
	s.memory = NewMemoryService(log)
	s.persist = NewPersistenceService(log)
	logSpine, err := h.journal.Restore(nil)
	if err != nil || logSpine == nil {
		if err == nil {
			err = fmt.Errorf("empty log")
		}
		s.harnessErr = fmt.Errorf("harness: initialize journal: %w", err)
	}
	s.persist.SetJournal(logSpine)
	s.perms.SetJournal(s.persist.Journal())
	// Approval-as-data (P1-2): persist pending approvals in the session
	// store, chain-bound to the tamper-evident securitylog. The ID
	// provider reads live, so records are keyed once SetPersistID assigns
	// the durable ID (resume/restore paths included).
	s.perms.SetPendingApprovalStore(NewFilePendingApprovalStore(""), s.SessionID)
	// Classifier-audit persistence: forward every classifier-stage
	// decision to the session security log (hash-only detail; skipped
	// for eval sessions inside recordClassifierDecision). Installed
	// here so sub-sessions built through this constructor inherit it.
	s.perms.SetClassifierAuditSink(s.recordClassifierDecision)
	// Guardrails (P1-2) default to an empty pass-through chain on the
	// tool service; hosts register named input/tool/output middleware via
	// Session.RegisterGuardrail.
	s.life.Pipeline().SetJournal(s.persist.Journal())
	// Wire goal.Change events: the planning GoalTracker emits goal.change
	// lifecycle events when goals are added/completed/failed (DSH goal.change seam).
	goalTracker := planning.NewGoalTracker()
	goalTracker.SetJournal(s.persist.Journal())
	s.goals = goalTracker
	// Emit the initial request header so the event spine records the durable
	// system prompt + tool surface (DSH request.header seam).
	if j := s.persist.Journal(); j != nil {
		toolNames := []string{}
		if registry != nil {
			toolNames = registry.ModelVisibleNames()
		}
		j.AppendRequestHeader(eventlog.RequestHeaderFact{
			System: systemPrompt,
			Tools:  toolNames,
			Reason: eventlog.RequestHeaderInitial,
		})
	}
	s.persist.SetAutoCompactThresholdPct(DefaultAutoCompactThresholdPct)
	s.persist.SetSystem(systemPrompt)
	s.tools = NewToolService(registry).WithMetrics(s.llm.Metrics()).WithTracer(oteltrace.NewTracer())
	s.tools.SetPipeline(DefaultToolPipeline())
	s.tools.onDeliverables = s.recordDeliverables
	s.fsObserver = NewFSObservationTracker(false)
	s.repeatGuard = MustNewRepeatToolGuard(DefaultRepeatToolReminderConfig())
	s.timeCtx, _ = NewTimeContextProvider(DefaultTimeContextConfig())
	s.tmuxCtx = NewTmuxContextProvider(TmuxContextConfig{Enabled: strings.TrimSpace(os.Getenv("TMUX_PANE")) != ""})
	s.timeline = tool.NewTimelineStore()
	s.goalDriver = planning.NewGoalRoundDriver()
	s.actionCards = toolsafety.NewActionCardStore(false)
	s.hookBridge = newHookBridgeCoordinator(s, cwd)
	s.forgeTracker = forge.NewSessionTracker(nil)
	s.tools.Pipeline().Register(tool.StagePreExecute, s.fsObserver.PreInterceptor())
	s.tools.Pipeline().Register(tool.StagePreExecute, s.hookBridge.PreInterceptor())
	s.tools.Pipeline().Register(tool.StagePostExecute, s.fsObserver.PostInterceptor())
	s.tools.Pipeline().Register(tool.StagePostExecute, s.hookBridge.PostInterceptor())
	s.tools.Pipeline().Register(tool.StagePostExecute, s.repeatGuard.Interceptor())
	privateTerminalOwner := sync.OnceValue(func() string { return "runtime-" + cryptorand.Text() })
	s.tools.WithExecutionDeps(toolExecutionDeps{
		terminalOwner: func() string {
			if id := s.SessionID(); id != "" {
				return id
			}
			return privateTerminalOwner()
		},
		permissions: s.perms,
		chat:        s.llm,
		memory:      s.memory,
		agentSpawn: func(ctx context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			if s.tools.AgentSpawnFn() == nil {
				return agentcontracts.SpawnResult{Status: agentcontracts.StatusFailed, Error: "agent spawning is unavailable"}, fmt.Errorf("agent spawning is unavailable")
			}
			return s.tools.AgentSpawnFn()(ctx, req)
		},
		askUser: func(question string) (string, error) {
			if s.perms.AskUserFn() == nil {
				return "", fmt.Errorf("ask-user callback is unavailable")
			}
			return s.perms.AskUserFn()(question)
		},
		checkApproval:      s.CheckApproval,
		recordPolicy:       s.recordPolicyObservation,
		recordVerification: s.recordVerificationObservation,
		redactOutput:       s.redactToolResult,
		contextWindow:      s.ContextWindowSize,
		lifecycle:          s.life,
		appendSystem:       s.AppendSystemContext,
		taskExec:           s.taskExecFromAgentSpawn(),
		schedule:           s.Schedule,
		tasks:              s.SessionTasks,
		checkpoint:         func(ctx context.Context) error { return checkpointPersistence(ctx, s.Persistence()) },
		timeline:           s.TimelineStore,
		sessionSend:        s.sendToOtherSession,
		forge:              s.ForgeTracker,
	})
	s.refreshContextWindowCache()
	s.life.SetAgentsAccumulator(agentsAccum)
	s.life.SetLintLoop(validation.NewLintLoop())
	s.life.SetTestLoop(validation.NewTestLoop())
	s.promptQueue = NewPromptQueue()
	// The steering queue is the host-facing splice point for mid-run user
	// guidance: the agent loop drains it between tool batches (see the
	// drain point in stream.go). Attached at construction so it exists
	// before any goroutine that can read it; hosts (TUI, daemon, exec)
	// Enqueue without racing the loop.
	s.persist.SetSteering(streaming.NewSteeringQueue())
	s.announcements = NewAnnouncementFeed()
	return s
}

// NewEvaluationSession drives the regular model/tool loop with fresh project
// context and private session state. Both directories belong to the trial.
func NewEvaluationSession(chat ChatClient, provider, model, systemPrompt string, registry *tool.Registry, workDir, stateDir string, inlineOutputLimit int) *Session {
	s := NewSessionWithClient(chat, provider, model, systemPrompt, registry, false)
	s.isolateEvaluation(workDir, stateDir, inlineOutputLimit)
	return s
}

func (s *Session) isolateEvaluation(workDir, stateDir string, inlineOutputLimit int) {
	s.evalStateDir = stateDir
	s.sec = &securityLog{dir: filepath.Join(stateDir, "security")}
	// Keep approval records + their chain inside the trial state dir.
	evalStore := NewFilePendingApprovalStore(stateDir)
	evalStore.ChainDir = filepath.Join(stateDir, "security")
	s.perms.SetPendingApprovalStore(evalStore, s.SessionID)
	s.tools.SetWorkingDir(workDir)
	// Trial writes must not touch caller state: suppress the /audit
	// file-modification log for evaluation sessions (the open would
	// otherwise create <StateDir>/audit on first tool execution).
	s.tools.SetFileAuditDisabled(true)
	s.tools.inlineOutputLimit = inlineOutputLimit
	s.SetAllowedDirs([]string{workDir})
	s.life.SetAgentsAccumulator(nil)
	s.SetSkillInvocationsEnabled(false)
	p := s.life.Pipeline()
	p.WorkspaceState = workflow.NewWorkspaceState(workDir)
	// Interactive path discovery and error suggestions consult the host filesystem.
	p.FileMentionDetector = nil
	p.ErrorRecovery = nil
	p.ExperienceStore.Dir = filepath.Join(stateDir, "experience")
	p.KnowledgeBase.Dir = filepath.Join(stateDir, "knowledge")
	p.FeedbackCollector.Dir = filepath.Join(stateDir, "feedback")
	// Trial verifiers own validation.
	s.life.SetLintLoop(nil)
}

// PromptQueue returns the session's prompt turn queue.
func (s *Session) PromptQueue() *PromptQueue {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.promptQueue == nil {
		return nil
	}
	return s.promptQueue
}

// Announcements returns the session's announcement feed.
func (s *Session) Announcements() *AnnouncementFeed {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.announcements == nil {
		return nil
	}
	return s.announcements
}

// ReattachTransport swaps the LLM client after deployment routing or provider.json changes.
// Also reattaches the ChatService so the agent loop's `s.ChatLLM().Stream`
// call site picks up the new client (Phase 7 migration).
func (s *Session) ReattachTransport(chat ChatClient, provider string, deploymentRouting bool) {
	if chat == nil {
		return
	}
	if s.llm == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostModel.Client = chat
	if p := strings.TrimSpace(provider); p != "" {
		s.hostModel.Provider = p
	}
	if s.harness.customModel {
		return
	}
	s.llm.Reattach(chat, strings.TrimSpace(provider))
	// Existing Relay sessions retain the routing mode chosen at creation.
	_ = deploymentRouting
}

// taskExecFromAgentSpawn returns the TaskRun executor: it spawns a general
// sub-agent to perform a stored task, feeding the task's description, active
// form, and checkpoint as the prompt. Nil agent-spawn capability disables the
// executor (the TaskRun tool then reports that no executor is configured).
func (s *Session) taskExecFromAgentSpawn() tool.TaskExecutorFunc {
	return func(ctx context.Context, t *tool.Task) (string, error) {
		if s == nil || s.tools == nil || s.tools.AgentSpawnFn() == nil {
			return "", fmt.Errorf("task execution unavailable: no agent spawn capability")
		}
		prompt := "Execute the following task and report results.\n\nSubject: " + t.Subject +
			"\n\nDescription: " + t.Description
		if t.ActiveForm != "" {
			prompt += "\n\n(You are working on: " + t.ActiveForm + ")"
		}
		if len(t.Checkpoint) > 0 {
			b, _ := json.Marshal(t.Checkpoint)
			prompt += "\n\nPrior progress (checkpoint): " + string(b)
		}
		res, err := s.tools.AgentSpawnFn()(ctx, agentcontracts.SpawnRequest{
			Prompt:       prompt,
			Description:  "Execute task " + t.ID,
			SubagentType: "general",
		})
		if err != nil {
			return "", err
		}
		if res.Status == agentcontracts.StatusFailed {
			if res.Output != "" {
				return "", fmt.Errorf("%s", res.Output)
			}
			return "", fmt.Errorf("task agent reported failure")
		}
		out := res.Output
		if res.Summary != "" {
			if out != "" {
				out += "\n"
			}
			out += res.Summary
		}
		return out, nil
	}
}

// SubSession clones transport and routing mode for explore/general sub-agents.
func (s *Session) SubSession(model, systemPrompt string, registry *tool.Registry) *Session {
	sub, _ := s.subSession(model, systemPrompt, registry, ChildPersona{})
	return sub
}

func (s *Session) subSession(model, systemPrompt string, registry *tool.Registry, persona ChildPersona) (*Session, error) {
	if registry == nil {
		if tools := s.Tools(); tools != nil {
			registry = tools.Registry()
		}
	}
	s.mu.RLock()
	h, host := s.harness, s.hostModel
	s.mu.RUnlock()
	if h.driver == nil {
		h = defaultHarnessServices
	}
	// For the injected backend retain compatibility with transports swapped at
	// runtime. Other plugins bind their own child transport to the host input.
	if !h.customModel && s.llm != nil {
		host = ModelBinding{Client: s.llm.Client(), Provider: s.llm.Provider(), DeploymentRouting: s.llm.DeploymentRouting()}
	}
	if p := persona.Loop; p != nil {
		if h.chatOnly && p.Name != "loop.chat" {
			return nil, fmt.Errorf("child loop %q exceeds parent's chat-only policy", p.Name)
		}
		h.driver, h.chatOnly = p.Loop, p.Name == "loop.chat"
	}
	if p := persona.Model; p != nil {
		h.model, h.customModel = p.Model, p.Name != "model.relay"
	}
	host.Model = model
	sub := newSessionWithServices(host, systemPrompt, registry, h)
	if persona.Model != nil && sub.ChatLLM().Client() == nil {
		return nil, fmt.Errorf("child model %q returned an empty transport", persona.Model.Name)
	}
	if s.life != nil {
		sub.SetSkillInvocationsEnabled(s.life.skillInvocationsEnabled())
	}
	if s.evalStateDir != "" {
		sub.isolateEvaluation(s.WorkingDir(), s.evalStateDir, s.tools.inlineOutputLimit)
	} else if cwd := s.WorkingDir(); cwd != "" {
		sub.SetWorkingDir(cwd)
	}
	// Propagate the lesson callback so sub-agent failures also persist
	// cross-session lessons.
	s.mu.RLock()
	sub.learnFn = s.learnFn
	sub.clarificationProvider = s.clarificationProvider
	sub.clarificationRecorder = s.clarificationRecorder
	sub.fixedPrompt = s.fixedPrompt
	sub.childPersona = s.childPersona
	sub.taskOwner = s.taskOwner
	if sub.taskOwner == nil {
		sub.taskOwner = s
	}
	sub.pluginHooks = s.pluginHooks
	toolHooks := s.toolHooks
	// Children inherit the parent's mission attribution so helpers spawned
	// by a mission worker stay billed to that mission; the child's own
	// SubagentID is set by its spawn site. The canonical quota project
	// key and worktree metadata inherit too: a SubSession keeps the
	// parent's working dir by default, so both stay accurate here.
	sub.usageAttrib = UsageAttribution{
		MissionID:       s.usageAttrib.MissionID,
		QuotaProjectKey: s.usageAttrib.QuotaProjectKey,
		WorktreePath:    s.usageAttrib.WorktreePath,
	}
	s.mu.RUnlock()
	sub.SetToolHooks(toolHooks)
	s.hookBridge.share(sub.hookBridge)
	// WireSubagent: propagate journal to sub-session's GoalTracker so
	// goal.change events on sub-agent forks also record into the spine.
	if j := s.persist.Journal(); j != nil && sub.goals != nil {
		sub.goals.SetJournal(j)
	}
	return sub, nil
}

func (s *Session) Model() string {
	if llm := s.ChatLLM(); llm != nil {
		return llm.Model()
	}
	return ""
}

func (s *Session) Provider() string {
	if llm := s.ChatLLM(); llm != nil {
		return llm.Provider()
	}
	return ""
}

func (s *Session) Metrics() *metrics.Registry {
	if s == nil || s.ChatLLM() == nil {
		return nil
	}
	return s.ChatLLM().Metrics()
}

// Logger returns the shared session logger through the observability boundary.
func (s *Session) Logger() *logger.Logger {
	if s == nil {
		return nil
	}
	if s.life != nil && s.life.Logger() != nil {
		return s.life.Logger()
	}
	if s.perms != nil && s.perms.Logger() != nil {
		return s.perms.Logger()
	}
	return logger.Default()
}

// TracerValue returns the session tracer through the observability boundary.
func (s *Session) TracerValue() *oteltrace.Tracer {
	if s == nil || s.tools == nil {
		return nil
	}
	return s.tools.Tracer()
}

// ChatLLM returns the extracted ChatService (Phase 1 of the god-object
// decomposition). New code should prefer this over the legacy Client /
// Provider / Model / Router fields. Returns nil only if the
// session was constructed without going through NewSessionWithClient,
// which should not happen in production.
func (s *Session) ChatLLM() *ChatService { return s.llm }

// PermSvc returns the extracted PermissionService (Phase 2). Returns
// nil only if the session was constructed without
// NewSessionWithClient, which should not happen in production.
func (s *Session) PermSvc() *PermissionService { return s.perms }

// LifecycleSvc returns the extracted LifecycleService (Phase 3).
func (s *Session) LifecycleSvc() *LifecycleService { return s.life }

// SetLearnFn installs the callback that persists structured lessons produced
// by failure reflection. Set it to a SelfImprover.Learn-compatible function
// to close the loop: reflections then survive the session.
func (s *Session) SetLearnFn(fn func(what, why, lesson, category string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.learnFn = fn
	s.mu.Unlock()
}

// SetArc attaches the session's durable conversation-arc sidecar.
func (s *Session) SetArc(a *conversationarc.Arc) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.arc = a
	s.mu.Unlock()
}

// Arc returns the attached conversation arc, or nil when none is set.
func (s *Session) Arc() *conversationarc.Arc {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	a := s.arc
	s.mu.RUnlock()
	return a
}

// Learn persists a lesson through the configured callback. Safe to call with
// nil session or no callback installed.
func (s *Session) Learn(what, why, lesson, category string) {
	if s == nil {
		return
	}
	s.mu.RLock()
	fn := s.learnFn
	s.mu.RUnlock()
	if fn != nil {
		fn(what, why, lesson, category)
	}
}

// MemorySvc returns the extracted MemoryService (Phase 4).
func (s *Session) MemorySvc() *MemoryService { return s.memory }

// Persistence returns the extracted PersistenceService (Phase 5).
// Provides the messages slice and system prompt (read/write) with
// the underlying RWMutex.
func (s *Session) Persistence() *PersistenceService {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	persist := s.persist
	s.mu.RUnlock()
	if persist != nil {
		return persist
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persist != nil {
		return s.persist
	}
	// A zero-value Session can still be used by narrow UI/test adapters. Keep
	// lazy service materialization for that compatibility case, but there is no
	// second transcript or system-prompt state to import.
	s.persist = NewPersistenceService(s.Logger())
	s.persist.SetJournal(eventlog.New(nil))
	return s.persist
}

// Tools returns the extracted ToolService (Phase 6).
func (s *Session) Tools() *ToolService { return s.tools }

// DeploymentRouting reports whether the chat client is catalog-backed
// (e.g. DeploymentRouter). Read through to the ChatService so there is
// no separate stored field to drift out of sync on ReattachTransport.
func (s *Session) DeploymentRouting() bool {
	if s.llm != nil {
		return s.llm.DeploymentRouting()
	}
	return false
}

// SubServices is the composed view of the 6 sub-services extracted
// in Phases 1-6 of the god-object decomposition. New code should
// prefer the SubServices() accessor over direct Session state.
// Existing code (cmd/, daemon/, multiagent/, …) continues to use
// the legacy fields until they're migrated.
//
// SubServices is a struct (not an interface) because all 6
// sub-services are concrete types; this keeps the API discoverable
// via godoc and avoids the indirection cost of interface dispatch
// on the agent-loop hot path.
type SubServices struct {
	LLM         *ChatService
	Perms       *PermissionService
	Life        *LifecycleService
	Memory      *MemoryService
	Persistence *PersistenceService
	Tools       *ToolService
}

// SubServices returns the 6 new sub-services. All sub-services are
// non-nil for a session constructed via NewSessionWithClient (the
// only production constructor); the nil cases are reachable only
// via direct struct literal construction in tests.
func (s *Session) SubServices() SubServices {
	if s == nil {
		return SubServices{}
	}
	return SubServices{
		LLM:         s.llm,
		Perms:       s.perms,
		Life:        s.life,
		Memory:      s.memory,
		Persistence: s.persist,
		Tools:       s.tools,
	}
}

// Goals returns the session's embedded GoalTracker for lifecycle goal management.
// Returns nil if no goal tracker is configured.
func (s *Session) Goals() *planning.GoalTracker {
	if s == nil {
		return nil
	}
	return s.goals
}

// SetFixedSystemPrompt preserves an explicit system prompt for conversational
// turns that would otherwise use the small-talk prompt.
func (s *Session) SetFixedSystemPrompt(prompt string) {
	s.mu.Lock()
	s.fixedPrompt = &prompt
	s.mu.Unlock()
}

func (s *Session) operatorPrompt() *string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.fixedPrompt
}

// projectInstructions returns what a sub-agent must know about the project,
// such as AGENTS.md. There is nothing if the user replaced Reflect's prompt by
// one without it.
func (s *Session) projectInstructions() string {
	text := strings.TrimSpace(reflectconfig.BuildInstructionContext(s.WorkingDir(), nil))
	if prompt := s.operatorPrompt(); prompt != nil && !strings.Contains(*prompt, text) {
		return ""
	}
	return text
}

// SetModel updates the active model for subsequent requests.
func (s *Session) SetModel(model string) {
	m := strings.TrimSpace(model)
	s.mu.Lock()
	s.hostModel.Model = m
	if s.llm != nil {
		if s.harness.customModel {
			s.mu.Unlock()
			return
		}
		s.llm.SetModel(m)
	}
	s.mu.Unlock()
	s.Cost.SetModel(m)
	s.syncCascadeDefaultModel()
	s.refreshContextWindowCache()
}

// syncCascadeDefaultModel keeps the cascade router aligned after /config model picks.
func (s *Session) syncCascadeDefaultModel() {
	if s == nil || s.LifecycleSvc() == nil || s.LifecycleSvc().Cascade() == nil {
		return
	}
	if m := strings.TrimSpace(s.Model()); m != "" {
		s.LifecycleSvc().Cascade().SetDefaultModel(m)
	}
}

// SetProvider updates the active provider for subsequent requests.
func (s *Session) SetProvider(provider string) {
	p := strings.TrimSpace(provider)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostModel.Provider = p
	if s.llm != nil && !s.harness.customModel {
		s.llm.SetProvider(p)
	}
}

// FSObserver returns the session's per-file observation and staleness tracker.
func (s *Session) FSObserver() *FSObservationTracker {
	if s == nil {
		return nil
	}
	return s.fsObserver
}

// SetStrictFSObservation toggles whether Edit/MultiEdit/StructuredEdit/Patch
// reject mutations on files that were never read in the session.
func (s *Session) SetStrictFSObservation(strict bool) {
	if s != nil && s.fsObserver != nil {
		s.fsObserver.SetStrictReadBeforeEdit(strict)
	}
}

// SetRepeatToolGuardConfig updates the session's repeat-tool-reminder config.
func (s *Session) SetRepeatToolGuardConfig(cfg RepeatToolReminderConfig) error {
	if s == nil || s.repeatGuard == nil {
		return nil
	}
	return s.repeatGuard.Configure(cfg)
}

// ConfigureTimeContext updates per-step clock/timezone injection settings.
func (s *Session) ConfigureTimeContext(cfg TimeContextConfig) error {
	if s == nil || s.timeCtx == nil {
		return nil
	}
	return s.timeCtx.Configure(cfg)
}

// ConfigureTmuxContext updates per-turn tmux location reporting settings.
func (s *Session) ConfigureTmuxContext(cfg TmuxContextConfig) {
	if s != nil && s.tmuxCtx != nil {
		s.tmuxCtx.Configure(cfg)
	}
}

// WorkspaceChanges returns the session's per-turn git/file change summary tracker.
func (s *Session) WorkspaceChanges() *deliverables.Tracker {
	if s == nil || s.tools == nil {
		return nil
	}
	return s.tools.WorkspaceChanges()
}

// recordDeliverables captures validated files declared by PresentTool.
func (s *Session) recordDeliverables(files []tool.PresentedFileSpec) {
	if s == nil || len(files) == 0 {
		return
	}
	s.mu.Lock()
	s.presented = append(s.presented, files...)
	s.mu.Unlock()
	if s.announcements != nil {
		names := make([]string, len(files))
		for i, f := range files {
			names[i] = f.Path
		}
		s.announcements.Post(AnnouncementInfo, "Presented: "+strings.Join(names, ", "), 0)
	}
}

// Deliverables returns a copy of files declared via Present during this session.
func (s *Session) Deliverables() []tool.PresentedFileSpec {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]tool.PresentedFileSpec, len(s.presented))
	copy(out, s.presented)
	return out
}

// TimelineStore returns the session's hierarchical task-tree store.
func (s *Session) TimelineStore() *tool.TimelineStore {
	if s == nil {
		return nil
	}
	return s.timeline
}

// GoalDriver returns the session's GoalRoundDriver coordinator.
func (s *Session) GoalDriver() *planning.GoalRoundDriver {
	if s == nil {
		return nil
	}
	return s.goalDriver
}

// ActionCards returns the session's post-answer ActionCardStore.
func (s *Session) ActionCards() *toolsafety.ActionCardStore {
	if s == nil {
		return nil
	}
	return s.actionCards
}

// HookBridge returns the session's Claude Code / Codex hooks.json bridge coordinator.
func (s *Session) HookBridge() *HookBridgeCoordinator {
	if s == nil {
		return nil
	}
	return s.hookBridge
}

// ForgeTracker returns the session's bound PR/MR change-request tracker.
func (s *Session) ForgeTracker() *forge.SessionTracker {
	if s == nil {
		return nil
	}
	return s.forgeTracker
}

// sendToOtherSession delivers a session-control message to a persisted session,
// rejecting self-targeting cleanly per DSH tool-session-control.
func (s *Session) sendToOtherSession(_ context.Context, targetID, message string) error {
	targetID = strings.TrimSpace(targetID)
	if s != nil && s.SessionID() != "" && targetID == s.SessionID() {
		return fmt.Errorf("SESSION_MESSAGE_SELF: cannot send message to current session %q", targetID)
	}
	// A session that is open elsewhere would lose this message or its own work.
	lock, err := session.AcquireExistingLock(targetID)
	if err != nil {
		return err
	}
	defer lock.Release()
	target, err := session.Load(targetID)
	if err != nil {
		return err
	}
	sender := "session"
	if s != nil && s.SessionID() != "" {
		sender = "session:" + s.SessionID()
	}
	target.Messages = append(target.Messages, session.Message{
		Role:    "user",
		Content: fmt.Sprintf("[Message from %s]\n%s", sender, message),
	})
	return session.Save(target)
}

// SetLifecycleHook installs a callback notified of extension lifecycle
// events: "prompt" on every user message, "session_end" on Close. It is
// host-wired (cmd) to the in-process extension runtime; nil disables it.
func (s *Session) SetLifecycleHook(fn func(event string)) {
	s.mu.Lock()
	s.lifecycleHook = fn
	s.mu.Unlock()
}

// SetToolHooks replaces the tool interceptors owned by the host, such as the
// pre and post hooks of extensions. register adds them to a pipeline and
// returns a function that removes them. Sub-sessions created from now on run
// the same ones: a hook that denies a tool also denies it to a sub-agent.
func (s *Session) SetToolHooks(register func(*tool.Pipeline) func()) {
	if s == nil || register == nil {
		return
	}
	remove := register(s.Tools().Pipeline())
	s.mu.Lock()
	previous := s.removeToolHooks
	s.toolHooks, s.removeToolHooks = register, remove
	s.mu.Unlock()
	if previous != nil {
		previous()
	}
}

// Close fires the session_end lifecycle event (idempotent) so hosts can
// notify extensions that this session is done.
func (s *Session) Close() {
	s.mu.Lock()
	hook := s.lifecycleHook
	s.lifecycleHook = nil
	s.mu.Unlock()
	if hook != nil {
		hook("session_end")
	}
}

func (s *Session) AddUser(content string) {
	s.mu.RLock()
	hook := s.lifecycleHook
	s.mu.RUnlock()
	if hook != nil {
		hook("prompt")
	}
	if s.repeatGuard != nil {
		s.repeatGuard.Reset()
	}
	if s.goalDriver != nil {
		s.goalDriver.NotifyUserInterjection()
	}
	if s.timeCtx != nil {
		s.timeCtx.NoteMessage(time.Now())
	}
	if p := s.Persistence(); p != nil {
		p.AddUser(content)
		if graph := p.Graph(); graph != nil {
			parentID := ""
			if head, err := graph.Head(); err == nil && head != nil {
				parentID = head.ID
			}
			_, _ = graph.Append(parentID, "user", content)
		}
	}
	if memSvc := s.MemorySvc(); memSvc != nil {
		if mem := memSvc.Memory(); mem != nil && strings.Contains(strings.ToLower(content), "remember") {
			go func(c string) {
				// Bound the call so a slow/hung memory backend cannot leak
				// this goroutine; the ctx now propagates to the backend.
				rCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := mem.Remember(rCtx, c, "user_explicit"); err != nil {
					slog.Warn("background memory remember failed", "error", err)
				}
			}(content)
		}
	}
}

// AddUserWithImage adds a user message with an attached image (base64-encoded).
// The imageType should be "image/png", "image/jpeg", etc.
func (s *Session) AddUserWithImage(content string, imageBase64 string, imageType string) {
	if p := s.Persistence(); p != nil {
		p.AddUserWithImage(content, imageBase64, imageType)
		if graph := p.Graph(); graph != nil {
			parentID := ""
			if head, err := graph.Head(); err == nil && head != nil {
				parentID = head.ID
			}
			_, _ = graph.Append(parentID, "user", content+" [image attached]")
		}
	}
}

func (s *Session) AddAssistant(content string) {
	if p := s.Persistence(); p != nil {
		p.AddAssistant(content)
		if graph := p.Graph(); graph != nil {
			parentID := ""
			if head, err := graph.Head(); err == nil && head != nil {
				parentID = head.ID
			}
			_, _ = graph.Append(parentID, "assistant", content)
		}
	}
}

// ForkConversation creates a new branch from a specific point in history.
// Returns the fork node ID and the messages up to that point.
func (s *Session) ForkConversation(nodeID string) (string, error) {
	p := s.Persistence()
	if p == nil {
		return "", nil
	}
	graph := p.Graph()
	if graph == nil {
		return "", nil
	}
	atHead := nodeID == s.ConvoHead()
	fork, err := graph.Fork(nodeID)
	if err != nil {
		return "", err
	}
	if atHead {
		// The branch starts with the whole conversation. The graph holds only
		// part of it: the agent's own answers and tool calls are not recorded.
		return fork.ID, nil
	}
	// Rebuild messages from the forked branch.
	history, err := graph.History(fork.ID)
	if err != nil {
		return "", err
	}
	msgs := make([]types.RelayMessage, 0, len(history))
	for _, node := range history {
		if node.Role == "user" || node.Role == "assistant" {
			msgs = append(msgs, types.RelayMessage{Role: node.Role, Content: node.Content})
		}
	}
	p.SetRawMessages(msgs)
	return fork.ID, nil
}

// SwitchBranch navigates to a different branch point and rebuilds messages.
func (s *Session) SwitchBranch(nodeID string) error {
	p := s.Persistence()
	if p == nil {
		return nil
	}
	graph := p.Graph()
	if graph == nil {
		return nil
	}
	if err := graph.SetHead(nodeID); err != nil {
		return err
	}
	history, err := graph.History(nodeID)
	if err != nil {
		return err
	}
	msgs := make([]types.RelayMessage, 0, len(history))
	for _, node := range history {
		if node.Role == "user" || node.Role == "assistant" {
			msgs = append(msgs, types.RelayMessage{Role: node.Role, Content: node.Content})
		}
	}
	p.SetRawMessages(msgs)
	return nil
}

// ListBranches returns child nodes (alternative branches) from a given node.
func (s *Session) ListBranches(nodeID string) ([]*session.ConversationNode, error) {
	p := s.Persistence()
	if p == nil {
		return nil, nil
	}
	graph := p.Graph()
	if graph == nil {
		return nil, nil
	}
	return graph.Branches(nodeID)
}

// ConvoHead returns the current conversation head node ID.
func (s *Session) ConvoHead() string {
	p := s.Persistence()
	if p == nil {
		return ""
	}
	graph := p.Graph()
	if graph == nil {
		return ""
	}
	if head, err := graph.Head(); err == nil && head != nil {
		return head.ID
	}
	return ""
}

// AppendSystemContext adds runtime context, such as /add-dir, to future model calls.
func (s *Session) AppendSystemContext(content string) {
	if p := s.Persistence(); p != nil {
		p.AppendSystemContext(content)
	}
}

// ReplaceSystemContextSection replaces the content of a system prompt section identified by its header.
// If the header is not found, appends the content as a new section.
func (s *Session) ReplaceSystemContextSection(header, content string) {
	if p := s.Persistence(); p != nil {
		p.ReplaceSystemContextSection(header, content)
	}
}

// SetLogger replaces the session logger.
func (s *Session) SetLogger(l *logger.Logger) {
	if l == nil {
		l = logger.Default()
	}
	if s.perms != nil {
		s.perms.SetLogger(l)
	}
	if s.life != nil {
		s.life.SetLogger(l)
	}
	if s.memory != nil {
		s.memory.SetLogger(l)
	}
	if s.persist != nil {
		s.persist.SetLogger(l)
	}
}

// SetAllowedDirs sets directories that file tools are allowed to access.
func (s *Session) SetAllowedDirs(dirs []string) {
	if s.perms != nil {
		s.perms.SetAllowedDirs(dirs)
	}
}

// SetAutoCompactThresholdPct sets the auto-compact threshold.
func (s *Session) SetAutoCompactThresholdPct(pct int) {
	if s.persist != nil {
		s.persist.SetAutoCompactThresholdPct(pct)
	}
}

// SetPinnedMessages sets the number of recent messages protected from compaction.
func (s *Session) SetPinnedMessages(n int) {
	if s.persist != nil {
		s.persist.SetPinnedMessages(n)
	}
}

// SetThinkingEnabled sets the generic host thinking/reasoning toggle on
// the ChatService (the source of truth).
func (s *Session) SetThinkingEnabled(v *bool) {
	if s.llm != nil {
		s.llm.SetThinkingEnabled(v)
	}
}

// SetGLMThinkingEnabled is a deprecated alias of SetThinkingEnabled.
func (s *Session) SetGLMThinkingEnabled(v *bool) {
	s.SetThinkingEnabled(v)
}

// SetSnapshots attaches the snapshot tracker. New code should call
// this instead of writing to the legacy s.Snapshots field directly.
func (s *Session) SetSnapshots(snap *snapshot.Tracker) {
	if s.tools != nil {
		s.tools.WithSnapshots(snap)
	}
}

// SetAutoCommit enables git auto-commit after successful Write/Edit tools.
func (s *Session) SetAutoCommit(enabled bool) {
	if s != nil && s.tools != nil {
		s.tools.SetAutoCommit(enabled)
	}
}

// EnableHunkTracking installs the P1-4 agent-hunk tracker and shadow
// snapshots for this session.
func (s *Session) EnableHunkTracking() {
	if s != nil && s.tools != nil {
		s.tools.EnableHunkTracking()
	}
}

// HunkTracker returns the session's P1-4 hunk tracker, or nil when disabled.
func (s *Session) HunkTracker() *hunkreview.Tracker {
	if s == nil || s.tools == nil {
		return nil
	}
	return s.tools.HunkTracker()
}

// SetHunkTracker installs an explicit P1-4 hunk tracker.
func (s *Session) SetHunkTracker(tr *hunkreview.Tracker) {
	if s != nil && s.tools != nil {
		s.tools.SetHunkTracker(tr)
	}
}

// SetShipAutoCommit toggles P1-4 auto-ship at successful turn end (opt-in,
// default off; see settings.ship_auto_commit).
func (s *Session) SetShipAutoCommit(enabled bool) {
	if s != nil && s.tools != nil {
		s.tools.SetShipAutoCommit(enabled)
	}
}

// ShipAutoCommit reports the P1-4 auto-ship opt-in.
func (s *Session) ShipAutoCommit() bool {
	if s == nil || s.tools == nil {
		return false
	}
	return s.tools.ShipAutoCommit()
}

// AutoCommit reports whether write tools auto-commit.
func (s *Session) AutoCommit() bool {
	if s == nil || s.tools == nil {
		return false
	}
	return s.tools.AutoCommit()
}

// SetAskUserFn sets the user-prompt callback. New code should
// call this instead of writing to the legacy s.AskUserFn field.
func (s *Session) SetAskUserFn(fn func(question string) (string, error)) {
	if s.perms != nil {
		s.perms.SetAskUserFn(fn)
	}
}

// SetPermissionFn configures the permission callback on PermissionService.
func (s *Session) SetPermissionFn(fn func(safety.PermissionRequest)) {
	if s.perms != nil {
		s.perms.SetPermissionFn(fn)
	}
}

// SetApproval sets the high-risk action gate on PermissionService.
func (s *Session) SetApproval(a *ApprovalGate) {
	if s.perms != nil {
		s.perms.SetApproval(a)
	}
}

// EnableTurnRecovery activates the opaque request-token escalation layer on
// the permission service (see PermissionService.EnableTurnRecovery).
func (s *Session) EnableTurnRecovery() {
	if s.perms != nil {
		s.perms.EnableTurnRecovery()
	}
}

// EscalatePermission re-opens a previously denied high-risk action by
// presenting the exact opaque permission_request_id (single-use). Delegate to
// the permission service.
func (s *Session) EscalatePermission(requestID string) bool {
	if s.perms == nil {
		return false
	}
	return s.perms.EscalatePermission(requestID)
}

// SetConversationGraph attaches Reflect's product-owned conversation graph and
// seeds it from an already-resumed linear transcript when the graph is new.
func (s *Session) SetConversationGraph(graph *session.ConversationGraph) {
	if s.persist != nil {
		s.persist.SetGraph(graph)
		if graph != nil && graph.Empty() {
			parentID := ""
			for _, message := range s.persist.RawMessages() {
				if message.Role != "user" && message.Role != "assistant" {
					continue
				}
				node, err := graph.Append(parentID, message.Role, message.Content)
				if err != nil {
					break
				}
				parentID = node.ID
			}
		}
	}
}

// SetContextWindowCached sets the catalog context window.
func (s *Session) SetContextWindowCached(n int) {
	if s.persist != nil {
		s.persist.SetContextWindowCached(n)
	}
}

// ContextWindowCachedValue returns the cached context window size.
func (s *Session) ContextWindowCachedValue() int {
	if s.persist != nil {
		return s.persist.ContextWindowCached()
	}
	return 0
}

// JournalTitle returns the deterministic, provider-free session title derived from the
// journal's model-visible messages. Callers that persist a session can store it on
// session.Session.Name when no explicit human-provided title exists (Phase 3 title seam).
func (s *Session) JournalTitle() string {
	if s == nil || s.Persistence() == nil {
		return ""
	}
	return s.Persistence().JournalTitle()
}

// JournalWire exports the session's append-only event spine for durable persistence.
// It returns nil when no journal is attached, so callers that persist the session
// can write the version-0 messages-only shape with no changes.
func (s *Session) JournalWire() []eventlog.WireEvent {
	if s == nil {
		return nil
	}
	p := s.Persistence()
	if p == nil || p.Journal() == nil {
		return nil
	}
	s.mu.RLock()
	journal := s.harness.journal
	log := p.Journal()
	s.mu.RUnlock()
	if journal == nil {
		journal = defaultHarnessServices.journal
	}
	wire, err := journal.Export(log)
	if err != nil {
		slog.Warn("marshal event journal", "error", err)
		return nil
	}
	return wire
}

// ReplayJournal rebuilds the append-only event spine from a persisted wire record and
// attaches it to persistence. The live transcript is not touched: this only restores
// the log so future appends continue the sequence and new projections stay faithful.
// A record that fails validation is returned as an error and leaves the journal
// untouched. A nil or empty record is a no-op (version-0 sessions).
func (s *Session) ReplayJournal(wire []eventlog.WireEvent) error {
	if s == nil || len(wire) == 0 {
		return nil
	}
	return s.restoreJournal(wire, nil)
}

// RestoreConversation replaces both the model transcript and its journal.
// Message-only sessions start a fresh journal seeded from their own history.
func (s *Session) RestoreConversation(messages []types.RelayMessage, wire []eventlog.WireEvent) error {
	if err := s.restoreJournal(wire, messages); err != nil {
		return err
	}
	s.LoadMessages(messages)
	return nil
}

func (s *Session) restoreJournal(wire []eventlog.WireEvent, seed []types.RelayMessage) error {
	p := s.Persistence()
	if p == nil {
		return fmt.Errorf("session: cannot attach journal without persistence")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	journal := s.harness.journal
	if journal == nil {
		journal = defaultHarnessServices.journal
	}
	log, err := journal.Restore(wire)
	if err != nil {
		return err
	}
	if log == nil {
		return fmt.Errorf("session: journal provider returned an empty log")
	}
	if len(wire) == 0 {
		var names []string
		if s.tools != nil && s.tools.Registry() != nil {
			names = s.tools.Registry().ModelVisibleNames()
		}
		log.AppendRequestHeader(eventlog.RequestHeaderFact{System: p.System(), Tools: names, Reason: eventlog.RequestHeaderInitial})
		SeedJournalMessages(log, seed)
	} else if len(seed) > 0 {
		// Restored wire may lag the live transcript (messages added after
		// the snapshot). Seed only the missing tail so the projection
		// replays to exactly seed, keeping Reconstructible() true.
		s.attachJournal(log)
		if proj := p.JournalProjection(); len(proj) < len(seed) {
			SeedJournalMessages(log, seed[len(proj):])
		}
		return nil
	}
	s.attachJournal(log)
	return nil
}

// Journal returns the session's event log journal, or nil.
func (s *Session) Journal() *eventlog.Log {
	if s == nil || s.Persistence() == nil {
		return nil
	}
	return s.Persistence().Journal()
}

// SetWorkingDir binds tool execution and project learnings to this session.
func (s *Session) SetWorkingDir(dir string) {
	s.tools.SetWorkingDir(dir)
	// Sub-sessions keep the hooks of their parent: in a worktree the untracked
	// ones, such as .claude/settings.local.json, would be missing.
	if s.taskOwner == nil {
		s.hookBridge.Reload(dir)
	}
	p := s.life.Pipeline()
	p.WorkspaceState = workflow.NewWorkspaceState(dir)
	if s.evalStateDir == "" {
		p.FileMentionDetector = history.NewFileMentionDetector(dir)
		s.life.SetAgentsAccumulator(prompts.NewAgentsAccumulator(dir))
	}
}

// WorkingDir returns the session's working directory.
func (s *Session) WorkingDir() string {
	if s == nil || s.tools == nil {
		return ""
	}
	return s.tools.WorkingDir()
}

// Cwd returns the session's working directory.
func (s *Session) Cwd() string {
	return s.WorkingDir()
}

// SetSkillInvocationsEnabled mounts session skill discovery. Evaluation
// sessions always keep host skills outside their isolated trial context.
func (s *Session) SetSkillInvocationsEnabled(enabled bool) {
	if s.life != nil {
		s.life.setSkillInvocationsEnabled(enabled && s.evalStateDir == "")
	}
}

// EnsureSkillCatalogStatement computes the current digest over model-invocable skills
// and emits a durable catalog message (or tombstone) on digest change. Unchanged requests add nothing.
func (s *Session) EnsureSkillCatalogStatement() string {
	if s == nil || s.evalStateDir != "" || s.life == nil || !s.life.skillInvocationsEnabled() || s.tools == nil || s.tools.Registry() == nil {
		return ""
	}
	_, hasSkillTool := s.tools.Registry().Get("Skill")
	if !hasSkillTool {
		_, hasSkillTool = s.tools.Registry().Get("skill")
	}
	if !hasSkillTool {
		return ""
	}

	cwd := s.WorkingDir()
	allSkills, err := plugin.DefaultRegistry.List(context.Background(), cwd)
	if err != nil {
		return ""
	}
	var invocable []plugin.SkillEntry
	for _, sk := range allSkills {
		if sk.Invocation.IsModelInvocable() {
			invocable = append(invocable, sk)
		}
	}

	digest := plugin.ComputeSkillDigest(invocable)

	s.mu.Lock()
	last := s.lastSkillCatalogDigest
	s.mu.Unlock()

	// Initial scan of raw messages to recover last digest if recovering session
	if last == "" {
		if p := s.Persistence(); p != nil {
			for _, m := range p.RawMessages() {
				if strings.HasPrefix(m.Content, "Available skills (digest: ") {
					if idx := strings.Index(m.Content, "):"); idx > 0 {
						prefix := "Available skills (digest: "
						last = m.Content[len(prefix):idx]
						s.mu.Lock()
						s.lastSkillCatalogDigest = last
						s.mu.Unlock()
					}
				}
			}
		}
	}

	if digest == "empty" && last == "" {
		return ""
	}

	if digest != last {
		msg := plugin.RenderSkillCatalogMessage(invocable, digest)
		if p := s.Persistence(); p != nil {
			p.AppendUserJournaled(types.RelayMessage{Role: "user", Content: msg})
		}
		s.mu.Lock()
		s.lastSkillCatalogDigest = digest
		s.mu.Unlock()
		return msg
	}
	return ""
}

// CostValue returns the session's cost accumulator (a pointer
// to a value type, so its methods can be called). New code
// should call this instead of reading s.Cost directly.
func (s *Session) CostValue() *cost.Cost {
	return &s.Cost
}

// Spend is what the session has used so far. The cost includes the work of
// delegated agents.
func (s *Session) Spend() session.Spend {
	usage := s.CostValue().Snapshot()
	spend := session.Spend{
		SpentUSD: usage.TotalCostUSD, Unpriced: usage.Unpriced,
		PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens,
		CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens,
	}
	if limits := s.LifecycleSvc().Limits(); limits != nil {
		spend.SpentUSD += limits.DelegatedCostUSD()
		spend.Unpriced = spend.Unpriced || limits.Unpriced()
	}
	return spend
}

// RestoreSpend lets a freshly mounted session, and its budget, continue from
// what was used before.
func (s *Session) RestoreSpend(saved session.Spend) {
	if saved == (session.Spend{}) {
		return
	}
	s.CostValue().Restore(cost.Snapshot{
		TotalCostUSD: saved.SpentUSD, Unpriced: saved.Unpriced,
		PromptTokens: saved.PromptTokens, CompletionTokens: saved.CompletionTokens,
		CacheReadTokens: saved.CacheReadTokens, CacheWriteTokens: saved.CacheWriteTokens,
	})
	if limits := s.LifecycleSvc().Limits(); limits != nil {
		limits.SetCostUSD(saved.SpentUSD)
		if saved.Unpriced {
			limits.MarkUnpriced()
		}
	}
}

// LoadMessages replaces the transcript without journaling. Callers that
// replace the journal first (RestoreConversation) must keep the two in
// sync themselves; a shrink here would journal a prune against the new
// log, dropping messages the restored journal still holds.
func (s *Session) LoadMessages(msgs []types.RelayMessage) {
	s.Persistence().LoadMessages(msgs)
}

func (s *Session) MessageCount() int {
	return len(s.Persistence().RawMessages())
}

// RawMessages returns the conversation messages for persistence.
//
// PersistenceService is the single source of truth for the live transcript:
// AddUser/AddAssistant and the agent loop (stream.go) all write through it,
// and compaction/governor paths read it. Delegating here means TUI/CLI
// consumers — notably saveSession — see the real, populated transcript.
func (s *Session) RawMessages() []types.RelayMessage {
	if p := s.Persistence(); p != nil {
		return p.RawMessages()
	}
	return nil
}

// Chat implements the LLMClient interface by delegating to the underlying client.
// This allows Session to be passed to components that need LLM access (e.g. Reflector, SelfReview).
func (s *Session) Chat(ctx context.Context, msgs []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	if s.ChatLLM() == nil {
		return nil, fmt.Errorf("session: no LLM client configured")
	}
	return s.ChatLLM().Chat(ctx, msgs, opts)
}

// Schedule returns the session's in-conversation schedule manager.
func (s *Session) Schedule() *schedule.Manager {
	if s == nil {
		return nil
	}
	p := s.Persistence()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scheduleManager == nil {
		s.scheduleManager = schedule.NewManager()
		s.attachSchedule(p.Journal())
	}
	return s.scheduleManager
}

// ResumeTurnSchedules delivers reminders to the next model request. The
// request-scoped daemon holds the writer lock only for this turn. Its tools
// use the same manager without leaving timers attached to an unloaded session.
func (s *Session) ResumeTurnSchedules() {
	p := s.Persistence()
	s.mu.Lock()
	if s.scheduleManager != nil {
		s.scheduleManager.Close()
	}
	manager := schedule.NewTurnManager(p.Journal())
	s.scheduleManager = manager
	s.mu.Unlock()
	manager.DeliverDue(time.Now(), func(item schedule.Item) error {
		p.AddUser(item.Message())
		return nil
	})
}

// attachSchedule runs with the session lock held. Delivery only accesses the
// persistence service, including when Attach replays overdue items inline.
func (s *Session) attachSchedule(log *eventlog.Log) {
	p := s.persist
	s.scheduleManager.Attach(log, func(item schedule.Item) error {
		content := item.Message()
		if sq := p.Steering(); sq != nil {
			sq.Enqueue(streaming.SteeringMessage{Content: content, Priority: 1})
		} else {
			p.AppendUserJournaled(types.RelayMessage{Role: "user", Content: content})
		}
		return nil
	})
}

// RemoveLastExchange removes the last user+assistant message pair.
func (s *Session) RemoveLastExchange() {
	msgs := s.Persistence().RawMessages()
	if len(msgs) < 2 {
		return
	}
	// Remove from the end until we've removed one user and one assistant message
	removed := 0
	for i := len(msgs) - 1; i >= 0 && removed < 2; i-- {
		role := msgs[i].Role
		if role == "user" || role == "assistant" {
			removed++
			msgs = msgs[:i]
		}
	}
	s.Persistence().SetRawMessages(msgs)
}

// StreamEvent is sent from the engine to the TUI.
type StreamEvent struct {
	Type     string // content, thinking, tool_use, tool_result, usage, compact, done, error, notice
	Content  string
	ToolName string
	ToolID   string
	// ToolState and ToolReason are populated for tool lifecycle events.
	ToolState  ToolState
	ToolReason ToolTerminalReason
	// ToolInput is the redacted input of a "tool_use" event.
	ToolInput map[string]any
	// FileChanges are the files the call of a "tool_result" event changed.
	FileChanges []FileChange
	// StopReason is set on "done" events; see StreamEvent.Incomplete.
	StopReason StopReason
	Usage      *StreamUsage // usage data for this event
	// Compaction metadata (Type == "compact")
	TokensBefore int
	TokensAfter  int
	// DroppedQueuedPrompts is populated only for Type == "notice"
	// events the daemon emits when queued follow-up/enqueue prompts
	// are dropped at the per-request cap: the count of dropped
	// prompts (never prompt content).
	DroppedQueuedPrompts int
}

// StreamUsage tracks token usage for a single stream event.
type StreamUsage struct {
	Estimated        bool   `json:"estimated,omitempty"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int    `json:"cache_write_tokens,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
}

// SetPluginHooks replaces this session's installed extension callbacks. In-flight
// turns retain their snapshot. Approval and host policy hooks keep their own scope.
func (s *Session) SetPluginHooks(handlers []hooks.Hook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pluginHooks = append([]hooks.Hook(nil), handlers...)
}
