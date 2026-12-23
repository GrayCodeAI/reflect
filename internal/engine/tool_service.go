package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/forge"
	"github.com/GrayCodeAI/reflect/internal/guardrail"

	"github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/deliverables"
	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/engine/ambiguity"
	"github.com/GrayCodeAI/reflect/internal/engine/planning"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/GrayCodeAI/reflect/internal/intelligence/repomap"
	"github.com/GrayCodeAI/reflect/internal/observability/metrics"
	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
	"github.com/GrayCodeAI/reflect/internal/prompts"
	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/schedule"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/terminal"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// ToolService is the Session's view of the tool execution surface:
// the tool registry, the post-call pipeline, blast-radius estimation,
// and the per-tool timeout. Extracted from Session in Phase 6 of the
// god-object decomposition (see docs/session-decomposition.md).
type ToolService struct {
	// Evaluation sessions retain bounded results inline without writing personal cache files.
	inlineOutputLimit int
	registry          *tool.Registry
	tracer            *oteltrace.Tracer
	agentSpawn        tool.AgentSpawnFn
	snapshots         SnapshotTracker
	snapshotFailed    atomic.Bool // whether the latest snapshot failed
	bgMu              sync.Mutex
	executionConfigMu sync.RWMutex
	terminals         *terminal.Store
	askUserQuestion   func(context.Context, tool.AskUserInput) (string, error)
	openBrowser       func(string) error
	workingDir        string
	workMode          WorkMode
	readOnlyBash      bool
	autoCommit        bool
	// hunkTracker (P1-4) records the per-turn agent patch set and shadow
	// snapshots; nil unless EnableHunkTracking was called at startup.
	hunkMu           sync.RWMutex
	hunkTracker      *hunkreview.Tracker
	workspaceChanges *deliverables.Tracker
	shipAutoCommit   bool
	bgManager        *tool.BackgroundAgentManager
	deps             toolExecutionDeps
	metrics          *metrics.Registry
	auditLog         *securitylog.Log
	// fileAuditDisabled suppresses file-audit recording entirely;
	// evaluation sessions set it via isolateEvaluation so trial writes
	// never touch the caller's state dir (mirrors the eval skips for
	// classifier-audit and usage/quota recording).
	fileAuditDisabled bool
	pipeline          *tool.Pipeline
	// guardrails is the named input/tool/output middleware layer (P1-2).
	// Materialized lazily from the environment; empty = pass-through.
	guardrails            *guardrail.Chain
	clarificationRecordFn func(question, answer, decision string)
	onDeliverables        func([]tool.PresentedFileSpec)
	unresolvedTopics      []string
	sandboxCfg            *sandbox.Config

	// semanticMu guards semanticIdx, the lazily-built local code-search index.
	semanticMu  sync.Mutex
	semanticIdx *repomap.SemanticIndex

	// hierarchyMu guards the session-total hierarchy budget state below:
	// hierarchySeen (files already delivered), hierarchyReserved
	// (in-flight reservations from concurrent calls), and the delivered /
	// reserved byte counters. ToolService is per-Session, so the budget
	// and dedup span one session only (see
	// docs/plans/top20-improve4-batch-d.md).
	hierarchyMu             sync.Mutex
	hierarchySeen           map[string]bool
	hierarchyReserved       map[string]hierarchyReservation
	hierarchyReservedBytes  int
	hierarchyDeliveredBytes int
	// hierarchyBudgetBytes is the session budget, resolved lazily from
	// the environment on first claim (0 = unresolved) so zero-value
	// ToolServices behave like constructor-built ones.
	hierarchyBudgetBytes int
}

// hierarchyReservation is one in-flight ClaimHierarchyInstruction hold:
// the file's full block size and the bytes allowed against the session
// budget until settlement.
type hierarchyReservation struct {
	candidateBytes int
	allowedBytes   int
}

// ClaimHierarchyInstruction reserves session hierarchy budget for one
// candidate file and reports how many of its block bytes may be delivered
// now (tool.HierarchyClaimer). It returns ok=false when the file was
// already delivered this session, another in-flight call holds a
// reservation for it, or the session budget
// (config.HierarchySessionBudgetBytesFromEnv, resolved once) is exhausted.
// A successful claim holds no permanent state: the reservation is
// converted by SettleHierarchyInstruction, which the caller must invoke
// exactly once with the formatter-reported delivered bytes.
func (s *ToolService) ClaimHierarchyInstruction(instructionPath string, candidateBytes int) (int, bool) {
	if s == nil || candidateBytes <= 0 {
		return 0, false
	}
	s.hierarchyMu.Lock()
	defer s.hierarchyMu.Unlock()
	if s.hierarchySeen[instructionPath] {
		return 0, false
	}
	if _, inFlight := s.hierarchyReserved[instructionPath]; inFlight {
		return 0, false
	}
	remaining := s.hierarchySessionBudgetLocked() - s.hierarchyDeliveredBytes - s.hierarchyReservedBytes
	if remaining <= 0 {
		return 0, false
	}
	allowed := candidateBytes
	if allowed > remaining {
		allowed = remaining
	}
	if s.hierarchyReserved == nil {
		s.hierarchyReserved = make(map[string]hierarchyReservation)
	}
	s.hierarchyReserved[instructionPath] = hierarchyReservation{candidateBytes: candidateBytes, allowedBytes: allowed}
	s.hierarchyReservedBytes += allowed
	return allowed, true
}

// SettleHierarchyInstruction completes a ClaimHierarchyInstruction
// reservation with the bytes actually delivered for the file: exactly
// those bytes (never the reservation) are charged to the session total.
// The file is marked delivered for the session when delivery was full
// (delivered == candidate) or a partial delivery of at least
// config.HierarchyPartialClaimThresholdBytes — re-delivering a partial
// would repeat the same prefix, as the formatter has no resume offset.
// A shorter partial (including 0 bytes, truncated away by the per-call
// cap) counts its bytes but leaves the claim alive for a later call.
// Settling a path with no reservation is a no-op.
func (s *ToolService) SettleHierarchyInstruction(instructionPath string, deliveredBytes int) {
	if s == nil {
		return
	}
	s.hierarchyMu.Lock()
	defer s.hierarchyMu.Unlock()
	res, ok := s.hierarchyReserved[instructionPath]
	if !ok {
		return
	}
	delete(s.hierarchyReserved, instructionPath)
	s.hierarchyReservedBytes -= res.allowedBytes
	if deliveredBytes < 0 {
		deliveredBytes = 0
	}
	if deliveredBytes > res.allowedBytes {
		deliveredBytes = res.allowedBytes
	}
	s.hierarchyDeliveredBytes += deliveredBytes
	if deliveredBytes >= res.candidateBytes || deliveredBytes >= config.HierarchyPartialClaimThresholdBytes {
		if s.hierarchySeen == nil {
			s.hierarchySeen = make(map[string]bool)
		}
		s.hierarchySeen[instructionPath] = true
	}
}

// HierarchyBudgetStatus is a read-only peek at the session hierarchy
// budget (tool.HierarchyBudgetPeeker): delivered bytes charged so far,
// the resolved session budget, the bytes still available for new claims
// (budget − delivered − in-flight reserved, clamped at 0 — exactly the
// ClaimHierarchyInstruction arithmetic), and the number of files marked
// delivered this session. It never reserves or settles anything.
func (s *ToolService) HierarchyBudgetStatus() (deliveredBytes, budgetBytes, remainingBytes, deliveredFiles int) {
	if s == nil {
		return 0, 0, 0, 0
	}
	s.hierarchyMu.Lock()
	defer s.hierarchyMu.Unlock()
	budgetBytes = s.hierarchySessionBudgetLocked()
	deliveredBytes = s.hierarchyDeliveredBytes
	remainingBytes = budgetBytes - deliveredBytes - s.hierarchyReservedBytes
	if remainingBytes < 0 {
		remainingBytes = 0
	}
	deliveredFiles = len(s.hierarchySeen)
	return deliveredBytes, budgetBytes, remainingBytes, deliveredFiles
}

// hierarchySessionBudgetLocked resolves the session budget once per
// ToolService from the environment. Callers must hold hierarchyMu.
func (s *ToolService) hierarchySessionBudgetLocked() int {
	if s.hierarchyBudgetBytes <= 0 {
		s.hierarchyBudgetBytes = config.HierarchySessionBudgetBytesFromEnv()
	}
	return s.hierarchyBudgetBytes
}

var (
	_ tool.HierarchyClaimer      = (*ToolService)(nil)
	_ tool.HierarchyBudgetPeeker = (*ToolService)(nil)
)

// semanticIndex returns the cached TF-IDF code-search index, building it from
// the working directory on first use. It is safe for concurrent callers.
func (s *ToolService) semanticIndex() (*repomap.SemanticIndex, error) {
	s.semanticMu.Lock()
	defer s.semanticMu.Unlock()
	if s.semanticIdx != nil {
		return s.semanticIdx, nil
	}
	dir := s.WorkingDir()
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if dir == "" {
		return nil, fmt.Errorf("code search unavailable: no working directory")
	}
	idx, err := repomap.BuildSemanticIndex(dir, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("code search index: %w", err)
	}
	s.semanticIdx = idx
	return idx, nil
}

// RefreshCodeIndex drops the cached semantic index so the next search rebuilds
// it from disk.
func (s *ToolService) RefreshCodeIndex() error {
	if s == nil {
		return nil
	}
	s.semanticMu.Lock()
	s.semanticIdx = nil
	s.semanticMu.Unlock()
	_, err := s.semanticIndex()
	return err
}

// EnableHunkTracking installs the P1-4 agent-hunk tracker + shadow
// snapshots for this session (idempotent). Called at startup by hosts that
// support /hunks, /diff checkpoint, and the Ship flow.
func (s *ToolService) EnableHunkTracking() {
	if s == nil {
		return
	}
	s.hunkMu.Lock()
	defer s.hunkMu.Unlock()
	if s.hunkTracker != nil {
		return
	}
	root := s.WorkingDir()
	if root == "" {
		root, _ = os.Getwd()
	}
	s.hunkTracker = hunkreview.NewTracker(root, "")
}

// SetHunkTracker installs an explicit tracker (tests/hosts with a session ID).
func (s *ToolService) SetHunkTracker(tr *hunkreview.Tracker) {
	if s == nil {
		return
	}
	s.hunkMu.Lock()
	defer s.hunkMu.Unlock()
	s.hunkTracker = tr
}

// HunkTracker returns the session's hunk tracker, or nil when disabled.
func (s *ToolService) HunkTracker() *hunkreview.Tracker {
	if s == nil {
		return nil
	}
	s.hunkMu.RLock()
	defer s.hunkMu.RUnlock()
	return s.hunkTracker
}

// SetShipAutoCommit toggles the P1-4 opt-in auto-ship at successful turn end.
func (s *ToolService) SetShipAutoCommit(enabled bool) {
	if s == nil {
		return
	}
	s.hunkMu.Lock()
	defer s.hunkMu.Unlock()
	s.shipAutoCommit = enabled
}

// ShipAutoCommit reports the auto-ship opt-in.
func (s *ToolService) ShipAutoCommit() bool {
	if s == nil {
		return false
	}
	s.hunkMu.RLock()
	defer s.hunkMu.RUnlock()
	return s.shipAutoCommit
}

// beginHunkTurn starts a fresh per-turn agent patch set (P1-4).
func (s *ToolService) beginHunkTurn(ctx context.Context) {
	if tr := s.HunkTracker(); tr != nil {
		if err := tr.BeginTurn(ctx); err != nil {
			slog.Warn("hunk tracker BeginTurn failed", "error", err)
		}
	}
}

// maybeAutoShip is the P1-4 opt-in auto-ship: when enabled, a successful
// turn ends by shipping (user dirty commit first, then agent commit with
// the Reflect-Session trailer). Failures are logged, never fail the turn.
func (s *ToolService) maybeAutoShip(ctx context.Context) {
	if s == nil || !s.ShipAutoCommit() {
		return
	}
	tr := s.HunkTracker()
	if tr == nil || len(tr.AgentFiles()) == 0 {
		return
	}
	hunks, err := tr.Hunks(ctx)
	if err != nil || len(hunks) == 0 {
		return
	}
	var diff strings.Builder
	for _, h := range hunks {
		if diff.Len() > 8000 {
			break
		}
		diff.WriteString(h.Patch)
	}
	msg, err := tool.GenerateCommitMessage(ctx, diff.String(), "")
	if err != nil || strings.TrimSpace(msg) == "" {
		msg = hunkreview.DefaultAgentShipMessage
	}
	if _, err := hunkreview.Ship(ctx, tr, hunkreview.ShipOptions{AgentMessage: msg}); err != nil && !errors.Is(err, hunkreview.ErrNothingToShip) {
		slog.Warn("auto-ship failed", "error", err)
	}
}

func (s *ToolService) SetAgentSpawnFn(fn tool.AgentSpawnFn) {
	if s != nil {
		s.agentSpawn = fn
	}
}

func (s *ToolService) AgentSpawnFn() tool.AgentSpawnFn {
	if s == nil {
		return nil
	}
	return s.agentSpawn
}

// SetAskUserQuestionFn installs a host callback that preserves the tool's
// choice labels and selection mode. Hosts without it use the text callback.
func (s *ToolService) SetAskUserQuestionFn(fn func(context.Context, tool.AskUserInput) (string, error)) {
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.askUserQuestion = fn
}

// SetOpenBrowserFn installs a host callback used by SpecMockup to open a local
// loopback preview URL in the user's browser. Leave nil in headless/test runs.
func (s *ToolService) SetOpenBrowserFn(fn func(string) error) {
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.openBrowser = fn
}

// toolExecutionDeps contains the service-owned collaborators needed for one
// raw tool invocation. Keeping these dependencies on ToolService removes the
// permission, approval, tracing, timeout, and retry boundary from Session;
// post-call product hooks remain in Session until the next migration slice.
type toolExecutionDeps struct {
	tasks              func() (*tool.TaskStore, error)
	terminalOwner      func() string
	schedule           func() *schedule.Manager
	permissions        *PermissionService
	chat               *ChatService
	memory             *MemoryService
	agentSpawn         tool.AgentSpawnFn
	askUser            func(string) (string, error)
	workingDir         string
	checkApproval      func(context.Context, string, map[string]interface{}) (bool, string)
	recordPolicy       func(types.ToolCall, string, bool, string)
	recordVerification func(types.ToolCall, string, bool)
	redactOutput       func(string) string
	contextWindow      func() int
	lifecycle          *LifecycleService
	appendSystem       func(string)
	taskExec           tool.TaskExecutorFunc
	checkpoint         func(context.Context) error
	timeline           func() *tool.TimelineStore
	sessionSend        func(context.Context, string, string) error
	forge              func() *forge.SessionTracker
}

// NewToolService constructs a ToolService with the given registry.
func NewToolService(registry *tool.Registry) *ToolService {
	return &ToolService{
		registry:         registry,
		guardrails:       newGuardrailChainFromEnv(),
		workspaceChanges: deliverables.NewTracker(),
	}
}

// WorkspaceChanges returns the session's per-turn workspace changes tracker.
func (s *ToolService) WorkspaceChanges() *deliverables.Tracker {
	if s == nil {
		return nil
	}
	return s.workspaceChanges
}

// Pipeline returns the tool interception pipeline (waterfall over the pre/post stages).
// Never nil: it is materialized on first access so callers can register before the
// service graph is fully wired. An empty pipeline is a strict pass-through.
func (s *ToolService) Pipeline() *tool.Pipeline {
	if s == nil {
		return nil
	}
	if s.pipeline == nil {
		s.pipeline = tool.NewPipeline()
	}
	return s.pipeline
}

// Guardrails returns the guardrail middleware chain (input/tool/output
// scopes, P1-2). It is materialized on first access from the environment
// (REFLECT_GUARDRAILS=off disables it; REFLECT_GUARDRAIL_SECRET_OUTPUT=1
// additionally registers the built-in secret-output guardrail — off by
// default); with nothing registered every check is a pass-through.
// Tool-scope checks run in ExecuteOne for every tool class including MCP
// — there is no bypass path.
func (s *ToolService) Guardrails() *guardrail.Chain {
	if s == nil {
		return guardrail.NewChain()
	}
	if s.guardrails == nil {
		s.guardrails = newGuardrailChainFromEnv()
	}
	return s.guardrails
}

// SetGuardrails replaces the guardrail chain (tests/composition roots).
func (s *ToolService) SetGuardrails(c *guardrail.Chain) {
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.guardrails = c
}

// RegisterGuardrail adds one named guardrail to the session chain.
func (s *ToolService) RegisterGuardrail(g guardrail.Guardrail) {
	s.Guardrails().Register(g)
}

// SetPipeline replaces the tool interception pipeline. New code should prefer
// s.Pipeline().Register(...) so registrations never clobber each other; SetPipeline
// exists for tests and for composition roots that build the pipeline wholesale.
func (s *ToolService) SetPipeline(p *tool.Pipeline) {
	s.executionConfigMu.Lock()
	s.pipeline = p
	s.executionConfigMu.Unlock()
}

// WithExecutionDeps binds the extracted service graph used by ExecuteOne.
func (s *ToolService) WithExecutionDeps(deps toolExecutionDeps) *ToolService {
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.deps = deps
	s.workingDir = deps.workingDir
	return s
}

// SetWorkingDir configures the preferred working directory for tool execution
// and graph observations.
func (s *ToolService) SetWorkingDir(dir string) {
	if s == nil {
		return
	}
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.workingDir = dir
	s.deps.workingDir = dir
}

// WorkingDir returns the preferred working directory for tool execution.
func (s *ToolService) WorkingDir() string {
	if s == nil {
		return ""
	}
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return s.workingDir
}

// SetReadOnlyBash enables the explore/plan Bash allowlist for this tool
// service and all subsequent tool contexts.
func (s *ToolService) SetReadOnlyBash(enabled bool) {
	if s == nil {
		return
	}
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.readOnlyBash = enabled
}

// ReadOnlyBash reports whether Bash is restricted to the explore/plan
// allowlist.
func (s *ToolService) ReadOnlyBash() bool {
	if s == nil {
		return false
	}
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return s.readOnlyBash
}

// SetAutoCommit enables git auto-commit after successful Write/Edit/StructuredEdit.
func (s *ToolService) SetAutoCommit(enabled bool) {
	if s == nil {
		return
	}
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.autoCommit = enabled
}

// AutoCommit reports whether write tools should auto-commit.
func (s *ToolService) AutoCommit() bool {
	if s == nil {
		return false
	}
	s.executionConfigMu.RLock()
	defer s.executionConfigMu.RUnlock()
	return s.autoCommit
}

// WithMetrics attaches the registry used for tool execution counters.
func (s *ToolService) WithMetrics(registry *metrics.Registry) *ToolService {
	s.metrics = registry
	return s
}

// WithTracer configures the OTel tracer.
func (s *ToolService) WithTracer(t *oteltrace.Tracer) *ToolService {
	s.tracer = t
	return s
}

// WithAuditLog configures the tamper-evident security event log.
// When set, every tool execution is recorded as a security event.
func (s *ToolService) WithAuditLog(l *securitylog.Log) *ToolService {
	s.auditLog = l
	return s
}

// SetFileAuditDisabled suppresses file-modification audit recording for
// this service (evaluation sessions set it in isolateEvaluation so
// trial writes never touch the caller's state dir). Must be called
// before first execution; safe on a nil receiver.
func (s *ToolService) SetFileAuditDisabled(disabled bool) {
	if s == nil {
		return
	}
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.fileAuditDisabled = disabled
}

// Process-wide shared file-audit handle backing the /audit
// file-modification summary. There is one open per process, not one per
// ToolService: no Session/ToolService Close lifecycle exists to hang a
// per-service close on, and hosts like the daemon mint a fresh service
// per request, which would otherwise accumulate fds until GC. The open
// is attempted once per process (failure warns once and stays nil).
// Day-rollover needs no lifecycle action — AuditLog.Record rotates
// internally — and process exit closes the fd implicitly. The handle
// binds to the state dir resolved at first open; production state dirs
// are fixed per process, and engine tests that switch REFLECT_STATE_DIR
// reset this state via resetSharedFileAuditForTest.
var (
	sharedFileAuditMu    sync.Mutex
	sharedFileAuditLog   *tool.AuditLog
	sharedFileAuditTried bool
)

// ensureFileAuditLog returns the process-wide shared file-modification
// audit log (tool.OpenAuditLog), opening it on first use. Gate order is
// load-bearing: the per-service suppression (SetFileAuditDisabled,
// evaluation sessions) and the REFLECT_AUDIT_LOG=off env gate are both
// checked before the shared cache is consulted, so a handle opened by a
// non-eval service never leaks into a suppressed service, and disabling
// via env still yields nil after the handle exists. It returns nil when
// any gate is off or the state dir is unwritable — audited best-effort,
// never a reason to fail tool calls.
func (s *ToolService) ensureFileAuditLog() *tool.AuditLog {
	if s == nil {
		return nil
	}
	s.executionConfigMu.RLock()
	disabled := s.fileAuditDisabled
	s.executionConfigMu.RUnlock()
	if disabled {
		return nil
	}
	if !tool.FileAuditEnabled() {
		return nil
	}
	sharedFileAuditMu.Lock()
	defer sharedFileAuditMu.Unlock()
	if sharedFileAuditTried {
		return sharedFileAuditLog
	}
	sharedFileAuditTried = true
	l, err := tool.OpenAuditLog()
	if err != nil {
		slog.Warn("file audit log unavailable; /audit will stay empty", "error", err)
		return nil
	}
	sharedFileAuditLog = l
	return sharedFileAuditLog
}

// Tracer returns the tool/runtime tracer shared by session loop spans.
func (s *ToolService) Tracer() *oteltrace.Tracer {
	if s == nil {
		return nil
	}
	return s.tracer
}

// WithSnapshots configures the snapshot tracker.
func (s *ToolService) WithSnapshots(snap SnapshotTracker) *ToolService {
	s.snapshots = snap
	return s
}

// WithBackgroundManager configures the background sub-agent manager.
func (s *ToolService) WithBackgroundManager(bm *tool.BackgroundAgentManager) *ToolService {
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	s.bgManager = bm
	return s
}

// EnsureBackgroundManager returns the configured background manager, creating
// one exactly once when the session has not supplied one. Tool execution may
// initialize this lazily from concurrent read-only calls, so the operation
// must be atomic at the service boundary.
func (s *ToolService) EnsureBackgroundManager() *tool.BackgroundAgentManager {
	if s == nil {
		return nil
	}
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.bgManager == nil {
		s.bgManager = tool.NewBackgroundAgentManager()
	}
	return s.bgManager
}

// Registry returns the tool registry.
func (s *ToolService) Registry() *tool.Registry { return s.registry }

// Classify splits tool calls into concurrent (read-only) and
// sequential (write) batches.
func (s *ToolService) Classify(calls []types.ToolCall) (concurrent, sequential []types.ToolCall) {
	for _, tc := range calls {
		if tool.IsReadOnly(tc.Name) {
			concurrent = append(concurrent, tc)
		} else {
			sequential = append(sequential, tc)
		}
	}
	return
}

// emitEvent sends an event to the stream channel, abandoning the send if the
// context is cancelled or the channel is nil. Without this, a consumer that
// stops draining (TUI quit, daemon client disconnect) blocks tool goroutines
// forever and ExecuteAll's wg.Wait() never returns.
func emitEvent(ctx context.Context, ch chan<- StreamEvent, ev StreamEvent) {
	if ch == nil {
		return
	}
	select {
	case ch <- ev:
	case <-ctx.Done():
	}
}

// ExecuteAll runs the complete tool batch pipeline. The service owns the
// public operation and callers no longer need to reach into Session's
// unexported execution method. An unconfigured service produces deterministic
// errors instead of panicking.
func (s *ToolService) ExecuteAll(ctx context.Context, calls []types.ToolCall, ch chan<- StreamEvent, turn int, intent string) []toolExecResult {
	if s == nil || s.deps.permissions == nil {
		results := make([]toolExecResult, len(calls))
		for i, call := range calls {
			msg := "tool execution service is unavailable"
			results[i] = toolExecResult{tc: call, output: msg, isErr: true, err: fmt.Errorf("%s", msg), state: ToolStateFailed, reason: ToolReasonPermission}
			emitEvent(ctx, ch, StreamEvent{Type: "tool_result", ToolName: call.Name, ToolID: call.ID, Content: msg, ToolState: ToolStateFailed, ToolReason: ToolReasonPermission})
		}
		return results
	}
	plannedCalls := make([]planning.PlannedCall, len(calls))
	concurrentCalls := make([]indexedToolCall, 0, len(calls))
	sequentialCalls := make([]indexedToolCall, 0, len(calls))
	for i, call := range calls {
		targets := s.ExtractTargets(call)
		plannedCalls[i] = planning.PlannedCall{ToolName: call.Name, Args: call.Arguments, Targets: targets}
		item := indexedToolCall{index: i, tc: call}
		if tool.IsReadOnly(call.Name) {
			concurrentCalls = append(concurrentCalls, item)
		} else {
			sequentialCalls = append(sequentialCalls, item)
		}
	}
	if report := planning.EstimateBlastRadius(plannedCalls); report.Radius.NeedsConfirmation() && ch != nil {
		msg := report.Message
		if extra := ambiguity.BlastRadiusFollowup(len(plannedCalls), s.UnresolvedTopics()); extra != "" {
			msg += "\n" + extra
		}
		emitEvent(ctx, ch, StreamEvent{Type: "blast_radius", Content: msg})
	}

	results := make([]toolExecResult, len(calls))
	readOnlySem := make(chan struct{}, maxConcurrentReadOnlyToolCalls)
	networkSem := make(chan struct{}, maxConcurrentNetworkReadOnlyToolCalls)
	var wg sync.WaitGroup
	for _, item := range concurrentCalls {
		wg.Add(1)
		go func(item indexedToolCall) {
			defer wg.Done()
			readOnlySem <- struct{}{}
			defer func() { <-readOnlySem }()
			if isNetworkReadOnlyTool(item.tc.Name) {
				networkSem <- struct{}{}
				defer func() { <-networkSem }()
			}
			results[item.index] = s.ExecuteOne(ctx, item.tc, nil, ch, turn, intent)
		}(item)
	}
	wg.Wait()
	// Reads run concurrently, then finish through the same product hooks and
	// terminal event boundary as writes. Completing in input order also keeps
	// result ordering deterministic without serializing filesystem inspection.
	for _, item := range concurrentCalls {
		results[item.index] = s.finishInvocation(ctx, results[item.index], ch, turn, intent)
	}
	for _, item := range sequentialCalls {
		raw := s.ExecuteOne(ctx, item.tc, nil, ch, turn, intent)
		results[item.index] = s.finishInvocation(ctx, raw, ch, turn, intent)
	}
	return results
}

func (s *ToolService) finishInvocation(ctx context.Context, result toolExecResult, ch chan<- StreamEvent, turn int, intent string) toolExecResult {
	window := 0
	if s.deps.contextWindow != nil {
		window = s.deps.contextWindow()
	}
	processed := s.PostProcess(ctx, result, turn, intent, window)
	return s.CompleteResult(ctx, processed, ch)
}

// runPreStage executes the StagePreExecute interceptors. It returns nil when the
// pipeline passes or is empty, and the interceptor's error when it short-circuits.
func (s *ToolService) runPreStage(ctx context.Context, tc types.ToolCall, override tool.Tool) error {
	if s == nil || s.pipeline == nil {
		return nil
	}
	return s.pipeline.Run(tool.StagePreExecute, ctx, tool.ToolRequest{Call: tc, Tool: override}, nil)
}

// emitApprovalHostEvent records a content-free approval host event:
// tool name + allow/deny decision only, never the approved arguments.
func emitApprovalHostEvent(toolName string, allowed bool) {
	decision := "deny"
	if allowed {
		decision = "allow"
	}
	oteltrace.EmitHostEvent(oteltrace.ApprovalEvent(toolName, decision))
}

func bool2tag(isErr bool) string {
	if isErr {
		return "pipeline_error"
	}
	return "pipeline_stop"
}

// Redact removes secrets from text that a host shows.
func (s *ToolService) Redact(text string) string {
	if s.deps.redactOutput == nil {
		return text
	}
	return s.deps.redactOutput(text)
}

// RedactedInput returns a call's input and one-line summary with secrets
// redacted, for hosts that show them. The input is nil when its redacted form
// is no longer valid.
func (s *ToolService) RedactedInput(name string, args map[string]any) (input map[string]any, summary string) {
	summary = ToolActivitySummary(name, args)
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, ""
	}
	if s.deps.redactOutput != nil {
		summary = s.deps.redactOutput(summary)
		raw = []byte(s.deps.redactOutput(string(raw)))
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil, summary
	}
	return input, summary
}

// ExecuteOne performs the service-owned tool invocation: event
// emission, permission/approval, tracing, tool context, lookup, timeout,
// retry, and raw execution. PostProcess and CompleteResult
// own the remaining result lifecycle.
func (s *ToolService) ExecuteOne(ctx context.Context, tc types.ToolCall, override tool.Tool, ch chan<- StreamEvent, turn int, intent string) toolExecResult {
	candidate := override
	if candidate == nil && s.registry != nil {
		candidate, _ = s.registry.Get(tc.Name)
	}
	if candidate != nil {
		// The model can call a tool by an alias, but rules, policies and
		// workspace paths only know its name.
		tc.Name = candidate.Name()
	}
	tc.Arguments = tool.WorkspaceArguments(canonicalToolName(tc.Name), tc.Arguments, s.WorkingDir())
	result := toolExecResult{tc: tc, state: ToolStateValidating}
	input, summary := s.RedactedInput(tc.Name, tc.Arguments)
	emitEvent(ctx, ch, StreamEvent{Type: "tool_use", ToolName: tc.Name, ToolID: tc.ID, Content: summary, ToolInput: input, ToolState: ToolStateValidating})
	var span *oteltrace.Span
	if s.tracer != nil {
		_, span = oteltrace.StartToolSpan(ctx, s.tracer, tc.Name, tc.ID)
	}
	finishDenied := func(tag string, msg string) toolExecResult {
		denyErr := fmt.Errorf("%s", msg)
		if span != nil {
			span.SetTag(tag, "true")
			// Ended-event path: emits tool.end (status error, kind only —
			// the denial message never travels in a host event).
			oteltrace.EndSpanWithError(span, denyErr)
		}
		result.output, result.isErr, result.err, result.span = msg, true, denyErr, nil
		result.state = ToolStateFailed
		switch tag {
		case "denied":
			result.reason = ToolReasonPermission
		case "approval_denied":
			result.reason = ToolReasonApproval
		case "error":
			result.reason = ToolReasonUnknown
		case "pipeline_error":
			result.reason = ToolReasonPipelineFailure
		default:
			result.reason = ToolReasonExecutionError
		}
		return result
	}
	// Relay hands over arguments that are no JSON object under "_raw". The tool
	// would run with its defaults, which nobody asked for.
	if raw, ok := tc.Arguments["_raw"].(string); ok && len(tc.Arguments) == 1 {
		problem := json.Unmarshal([]byte(raw), &map[string]any{})
		return finishDenied("bad_arguments", fmt.Sprintf("%s was not run: its arguments are not a complete JSON object (%v). If the output limit cut them off, make smaller calls.", tc.Name, problem))
	}
	if s.deps.permissions == nil {
		return finishDenied("denied", "permission service is unavailable")
	}
	// Dynamic tools may be registered after the session's initial permission
	// snapshot. Observe the concrete implementation immediately before policy
	// evaluation so external MCP/plugin tools cannot inherit registry trust.
	if external, ok := candidate.(tool.UntrustedTool); ok && external.Untrusted() {
		s.deps.permissions.MarkToolUntrusted(tc.Name)
	}
	// Guardrail tool scope (P1-2): named host middleware runs before the
	// permission prompt and before execution for every tool class —
	// built-in, plugin, and MCP alike (candidate lookup above already
	// marked external tools untrusted; membership grants no bypass). A
	// trip aborts with a typed TripwireError preserved in result.err so
	// the turn loop can abort the turn instead of feeding it to the model.
	if gr := s.Guardrails(); !gr.Empty() {
		if tripErr := gr.RunTool(ctx, tc.Name, tc.ID, tc.Arguments); tripErr != nil {
			if span != nil {
				span.SetTag("guardrail_trip", "true")
				oteltrace.EndSpanWithError(span, tripErr)
			}
			result.output = tripErr.Error()
			result.isErr = true
			result.err = tripErr
			result.span = nil
			result.state = ToolStateFailed
			result.reason = ToolReasonPermission
			return result
		}
	}
	if reason := s.workModeRestriction(tc.Name); reason != "" {
		return finishDenied("denied", reason)
	}
	result.state = ToolStatePermissionWait
	// Spec-stage gate (proposal C): enforced here, in the tool execution layer,
	// independent of the permission/autonomy engine. Blocks writes/exec during
	// an active spec workflow until ApproveImplementation.
	if s.deps.permissions != nil {
		if d, handled := s.deps.permissions.SpecStageDecision(ctx, safety.ToolCallInfo{Name: tc.Name, ID: tc.ID, Args: tc.Arguments, WorkingDir: s.WorkingDir()}, tc.Name); handled && d.Outcome == safety.DecisionDeny {
			return finishDenied("denied", d.Message)
		}
	}
	decision := s.deps.permissions.CheckToolDecision(ctx, safety.ToolCallInfo{Name: tc.Name, ID: tc.ID, Args: tc.Arguments, WorkingDir: s.WorkingDir()})
	granted, denyMsg := decision.Outcome == safety.DecisionAllow, decision.Message
	emitApprovalHostEvent(tc.Name, granted)
	if s.deps.recordPolicy != nil {
		s.deps.recordPolicy(tc, "permission", granted, denyMsg)
	}
	if !granted {
		return finishDenied("denied", denyMsg)
	}
	// Tool pipeline (stage pre): the deepseek-harness tools/pre-execute
	// waterfall. An empty pipeline is a strict pass-through; once registered,
	// the first interceptor to short-circuit stops the call before approval and
	// execution. Runs after the permission engine, which can only loosen — never
	// gate — an instrumented interceptor decision, preserving fail-closed ordering.
	if err := s.runPreStage(ctx, tc, override); err != nil {
		var sc *tool.ShortCircuit
		if errors.As(err, &sc) {
			msg, isErr := sc.ToolError()
			if msg != "" {
				return finishDenied(bool2tag(isErr), msg)
			}
			// Silent short-circuit: no model-visible message. Stop the call
			// without surfacing an error.
		}
		return finishDenied("pipeline_error", err.Error())
	}
	if s.auditLog != nil {
		_, _ = s.auditLog.Append(
			securitylog.SeverityInfo,
			"tool_exec",
			fmt.Sprintf("tool=%s session=%s", tc.Name, tc.ID),
			tc.Name, tc.ID,
		)
	}
	if s.metrics != nil {
		s.metrics.Counter("tool_exec_total").Inc()
	}
	approved, approvalDeny := true, ""
	if s.deps.checkApproval != nil {
		approved, approvalDeny = s.deps.checkApproval(ctx, tc.Name, tc.Arguments)
	}
	if s.deps.permissions.ApprovalEnabled() {
		emitApprovalHostEvent(tc.Name, approved)
		if s.deps.recordPolicy != nil {
			s.deps.recordPolicy(tc, "approval", approved, approvalDeny)
		}
	}
	if !approved {
		return finishDenied("approval_denied", approvalDeny)
	}
	if s.deps.checkpoint != nil {
		if cpErr := s.deps.checkpoint(ctx); cpErr != nil {
			return finishDenied("checkpoint_failed", cpErr.Error())
		}
	}
	path, _ := pathArgument(tc.Arguments)
	hooks.ExecuteAsync(ctx, hooks.EventPreTool, map[string]interface{}{"tool": tc.Name, "args": tc.Arguments, "path": path})
	inputJSON, _ := json.Marshal(tc.Arguments)
	var commitChat func(context.Context, string) (string, error)
	if s.deps.chat != nil {
		commitChat = func(chatCtx context.Context, prompt string) (string, error) {
			resp, err := s.deps.chat.Chat(chatCtx, []types.RelayMessage{{Role: "user", Content: prompt}}, types.ChatOptions{Provider: s.deps.chat.Provider(), Model: s.deps.chat.Model(), MaxTokens: 256})
			if err != nil {
				return "", err
			}
			if resp == nil {
				return "", fmt.Errorf("commit message model returned no response")
			}
			return resp.Content, nil
		}
	}
	var available []tool.Tool
	if s.registry != nil {
		// Full primary set so ToolSearch can discover lazy/optional tools.
		available = s.registry.PrimaryTools()
	}
	var approvedCommand string
	if decision.Approved {
		approvedCommand = safety.ActionText(tc.Name, tc.Arguments)
	}
	changes := &fileChanges{dir: s.WorkingDir()}
	s.executionConfigMu.RLock()
	askQuestion := s.askUserQuestion
	openBrowser := s.openBrowser
	terminals := s.terminals
	s.executionConfigMu.RUnlock()
	toolCtx := tool.WithToolContext(ctx, &tool.ToolContext{
		Terminals: terminals, TerminalOwner: s.deps.terminalOwner,
		Schedule:            s.deps.schedule,
		Tasks:               s.deps.tasks,
		AgentSpawnFn:        s.deps.agentSpawn,
		AskUserFn:           s.deps.askUser,
		AskUserQuestionFn:   askQuestion,
		OpenBrowserFn:       openBrowser,
		HierarchyClaim:      s,
		AuditLog:            s.ensureFileAuditLog(),
		AuditToolName:       tc.Name,
		CommitMessageChatFn: commitChat,
		SpecSlugGet:         func() string { return s.deps.permissions.SpecSlug() },
		SpecSlugSet:         func(slug string) { s.deps.permissions.SetSpecSlug(slug) },
		SpecPhaseGet:        func() (int, int) { return s.deps.permissions.SpecPhaseProgress() },
		SpecPhaseAdvance:    func() (int, int) { return s.deps.permissions.AdvanceSpecPhase() },
		SpecRestartStage:    func(newSlug string) { s.deps.permissions.RestartSpec(newSlug) },
		AllowedDirectories:  s.deps.permissions.AllowedDirs(),
		BackgroundManager:   s.EnsureBackgroundManager(),
		ReadOnlyBash:        s.ReadOnlyBash(),
		WorkingDir:          s.WorkingDir(),
		SetWorkingDir:       s.SetWorkingDir,
		AvailableTools:      available,
		Registry:            s.registry,
		AutoCommit:          s.AutoCommit(),
		ClarificationRecord: s.ClarificationRecordFn(),
		Sandbox:             s.SandboxConfig(),
		OnDeliverables:      s.onDeliverables,
		Timeline:            s.deps.timeline,
		SessionSendFn:       s.deps.sessionSend,
		Forge:               s.deps.forge,
		// P1-4: tool-layer file-mutation hooks feeding the hunk and workspace-changes trackers.
		BeforeFileMutate: func(path string) {
			changes.begin(path)
			if tr := s.HunkTracker(); tr != nil {
				tr.BeforeMutate(path)
			}
			if wc := s.WorkspaceChanges(); wc != nil {
				wc.BeforeMutate(path)
			}
		},
		AfterFileMutate: func(path string) {
			if tr := s.HunkTracker(); tr != nil {
				tr.AfterMutate(path)
			}
			if wc := s.WorkspaceChanges(); wc != nil {
				wc.AfterMutate(path)
			}
		},
		PermissionCheck: func(pctx context.Context, name string, args map[string]interface{}) (bool, string) {
			if s.deps.permissions == nil {
				return false, "permission service is unavailable"
			}
			if s.registry != nil {
				if t, ok := s.registry.Get(name); ok {
					name = t.Name()
				}
			}
			d := s.deps.permissions.EvaluateTool(pctx, safety.ToolCallInfo{Name: name, Args: args, WorkingDir: s.WorkingDir()})
			if d.Outcome == safety.DecisionAllow {
				return true, ""
			}
			if d.Message != "" {
				return false, d.Message
			}
			return false, "permission denied"
		},
		ApprovedCommand: approvedCommand,
		TaskExecutor:    s.deps.taskExec,
		// Semantic code search backed by the local TF-IDF index. The index is
		// built lazily from the working directory and cached on the service.
		CodeSearchFn: func(cctx context.Context, query string, limit int) ([]tool.CodeSearchResult, error) {
			idx, err := s.semanticIndex()
			if err != nil {
				return nil, err
			}
			chunks := idx.Search(query, limit)
			out := make([]tool.CodeSearchResult, 0, len(chunks))
			for _, c := range chunks {
				out = append(out, tool.CodeSearchResult{
					Path:      c.Path,
					StartLine: c.StartLine,
					EndLine:   c.EndLine,
					Content:   c.Content,
					Language:  tool.LanguageForFile(c.Path),
				})
			}
			return out, nil
		},
		RefreshCodeIndexFn: func(cctx context.Context) error {
			s.semanticMu.Lock()
			s.semanticIdx = nil
			s.semanticMu.Unlock()
			_, err := s.semanticIndex()
			return err
		},
	})
	t := override
	if t == nil && s.registry != nil {
		var ok bool
		t, ok = s.registry.Get(tc.Name)
		if !ok {
			return finishDenied("error", fmt.Sprintf("Error: unknown tool: %s", tc.Name))
		}
	}
	if t == nil {
		return finishDenied("error", "Error: tool is unavailable")
	}
	if program, ok := t.(tool.RunCodeTool); ok {
		program.Call = func(subCtx context.Context, name string, args map[string]any) (string, bool) {
			if s.registry == nil || !s.registry.IsModelVisible(name) {
				return fmt.Sprintf("tool %q is unavailable to this session", name), true
			}
			selected, ok := s.registry.Get(name)
			if !ok || selected.Name() != name || name == program.Name() {
				return "program requires a registered primary tool name", true
			}
			if lim := s.deps.lifecycle; lim != nil && lim.Limits() != nil {
				if exceeded, reason := lim.Limits().IsExceeded(); exceeded {
					return reason, true
				}
			}
			subCall := types.ToolCall{ID: "program-" + rand.Text(), Name: name, Arguments: args}
			result := s.ExecuteAll(subCtx, []types.ToolCall{subCall}, ch, turn, intent)[0]
			return result.output, result.isErr
		}
		t = program
	}
	result.state = ToolStateExecuting
	// Tool-declared timeout policy (DSH tool-declared-budget parity): the
	// tool's own declared budget wins; tools that don't declare one keep the
	// name-based fallback. Zero-config — declaring tools opt in by
	// implementing tool.TimeoutProvider.
	timeout := toolTimeout(tc.Name)
	if declared := tool.TimeoutOf(t); declared > 0 {
		timeout = declared
	}
	toolCtx, cancel := context.WithTimeout(toolCtx, timeout)
	var output string
	var execErr error
	if rpp, ok := t.(tool.RetryPolicyProvider); ok {
		output, execErr = tool.RetryExecutor(toolCtx, t, inputJSON, rpp.RetryPolicy())
	} else {
		output, execErr = tool.RetryExecutor(toolCtx, t, inputJSON, tool.DefaultRetryPolicy())
	}
	// Only a deadline this call imposed on the execution context is labelled
	// TOOL_TIMEOUT; a DeadlineExceeded the tool produced on its own (while the
	// outer budget was still live) keeps the generic error vocabulary.
	timedOut := errors.Is(execErr, context.DeadlineExceeded) && toolCtx.Err() == context.DeadlineExceeded
	cancel()
	// The execution was attempted: a persisted approval for this call (if
	// any) is consumed here so it cannot be replayed on resume for a call
	// that already ran. Denied/short-circuited calls never reach this
	// point and keep their record for resume revalidation.
	if s.deps.permissions != nil {
		s.deps.permissions.ConsumePendingApproval(tc.ID)
	}
	// Guardrail output scope (P1-2): inspect the raw result before it is
	// post-processed, persisted, or shown to the model. A trip replaces
	// the output with the typed trip error and fails the call; the turn
	// loop aborts the turn on TripwireError.
	if gr := s.Guardrails(); !gr.Empty() {
		if tripErr := gr.RunOutput(ctx, tc.Name, tc.ID, output, execErr != nil); tripErr != nil {
			output, execErr = tripErr.Error(), tripErr
		}
	}
	result.output, result.err, result.isErr, result.span = output, execErr, execErr != nil, span
	result.state = ToolStateCompleted
	result.reason = ToolReasonCompleted
	if result.isErr {
		result.state = ToolStateFailed
		result.reason = ToolReasonExecutionError
		// Preserve any partial output the tool produced before failing so the
		// LLM can see what happened, then append the error. A deadline that
		// won surfaces the structured TOOL_TIMEOUT vocabulary so the model sees
		// how long it waited instead of a raw "context deadline exceeded".
		reason := execErr.Error()
		if timedOut {
			result.state = ToolStateTimedOut
			result.reason = ToolReasonTimeout
			reason = "tool call timed out after " + timeout.String() + " (code TOOL_TIMEOUT)"
		} else if errors.Is(execErr, context.Canceled) {
			result.state = ToolStateCancelled
			result.reason = ToolReasonCancelled
			reason = "cancelled before it finished"
		}
		result.output = output + "\n\nError: " + reason
	}
	// Also after a failure: a tool can stop halfway through its files.
	changes.done(func(before, after shownFile) {
		result.changes = append(result.changes, fileChange(before, after, s.deps.redactOutput))
		if life := s.deps.lifecycle; life != nil {
			if problem := life.LintLoop().AfterEdit(ctx, before.path, before.text, after.text); problem != "" {
				result.problems = append(result.problems, problem)
			}
		}
	})
	return result
}

// NormalizeOutput applies the deterministic context-safety policy to a tool
// result before it is persisted or sent to the model. Keeping this in the
// tool service makes output limits consistent for agent-loop and slash-command
// execution paths.
func (s *ToolService) NormalizeOutput(output, canonicalTool, toolID string, contextWindow int) string {
	if s.inlineOutputLimit > 0 {
		if len(output) > s.inlineOutputLimit {
			return truncateOutputStructurally(output, s.inlineOutputLimit)
		}
		return output
	}
	maxChars := 50000
	if contextWindow > 0 {
		dynamic := contextWindow * 20 / 100 * 4
		if dynamic < 5000 {
			dynamic = 5000
		}
		if dynamic < maxChars {
			maxChars = dynamic
		}
	}
	compressBudget := maxChars / 2
	if len(output) > compressBudget {
		compressed, tokens := token.CompressForContext(output, compressBudget/4)
		if tokens > 0 && tokens < token.CountTokensFast(output) {
			output = compressed
		}
	}
	if len(output) > maxChars {
		output = truncateOutputStructurally(output, maxChars)
	}
	return maybeSpillToolOutput(output, canonicalTool, toolID)
}

// truncateOutputStructurally trims oversized tool output at a structural
// boundary instead of a raw byte cut, so JSON-ish results keep whole lines
// (or whole array elements) rather than being chopped mid-object (Phase 3).
func truncateOutputStructurally(output string, maxChars int) string {
	if len(output) <= maxChars {
		return output
	}
	trimmed := strings.TrimLeft(output, " \t\r\n")
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		// Pretty-printed: prefer the last newline before the cap.
		if cut := strings.LastIndex(output[:maxChars], "\n"); cut >= 0 {
			return appendElisionMarker(output[:cut], output[cut:])
		}
		// Single-line JSON: splice at the last TOP-LEVEL element separator so
		// each kept record stays complete (a naive comma search can land
		// inside an object, orphaning half a record on both sides).
		if cut := lastTopLevelComma(output, maxChars); cut > 0 {
			return appendElisionMarker(output[:cut+1], output[cut+1:])
		}
		// No safe splice: fall back to the byte cap, snapped to a rune
		// boundary so the kept prefix and the dropped remainder both
		// stay valid UTF-8.
		kept := toolsafety.TruncateToUTF8Boundary(output, maxChars)
		return appendElisionMarker(kept, output[len(kept):])
	}
	// Plain text: cut at the last line boundary to keep whole lines.
	if cut := strings.LastIndex(output[:maxChars], "\n"); cut > 0 {
		return appendElisionMarker(output[:cut], output[cut:])
	}
	kept := toolsafety.TruncateToUTF8Boundary(output, maxChars)
	return appendElisionMarker(kept, output[len(kept):])
}

// lastTopLevelComma returns the index of the last comma at bracket depth 1
// within s[:limit] of an outer array/object, or -1.
func lastTopLevelComma(s string, limit int) int {
	depth := 0
	inStr := false
	esc := false
	last := -1
	n := limit
	if n > len(s) {
		n = len(s)
	}
	for i := 0; i < n; i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 1 {
				last = i
			}
		}
	}
	return last
}

// PostProcess applies the domain mutation/validation hooks that follow a raw
// tool invocation. It is intentionally separate from CompleteResult so the
// final event contract remains uniform even when a hook changes the output or
// converts a successful mutation into an error.
func (s *ToolService) PostProcess(ctx context.Context, result toolExecResult, turn int, intent string, contextWindow int) toolExecResult {
	output, isErr := result.output, result.isErr
	canonical := canonicalToolName(result.tc.Name)
	life := s.deps.lifecycle
	if life != nil && life.Limits() != nil {
		life.Limits().RecordToolCall(result.tc.Name)
	}
	if life != nil && life.Beliefs() != nil && (canonical == "Read" || canonical == "Grep" || canonical == "Glob" || canonical == "LS") {
		subject := result.tc.Name
		if p, ok := pathArgument(result.tc.Arguments); ok {
			subject = p
		}
		contentSummary := output
		if len(contentSummary) > 200 {
			contentSummary = toolsafety.TruncateToUTF8Boundary(contentSummary, 200)
		}
		life.Beliefs().Record("file_purpose", subject, contentSummary, turn)
	}
	if s.deps.memory != nil && s.deps.memory.Enhanced() != nil && (canonical == "Read" || canonical == "Edit" || canonical == "Write") {
		if p, ok := pathArgument(result.tc.Arguments); ok && p != "" {
			if proactiveCtx := s.deps.memory.Enhanced().ProactiveContextForFile(p); proactiveCtx != "" && s.deps.appendSystem != nil {
				s.deps.appendSystem(proactiveCtx)
			}
		}
	}
	if life != nil && life.Beliefs() != nil && (canonical == "Write" || canonical == "Edit") {
		if p, ok := pathArgument(result.tc.Arguments); ok {
			life.Beliefs().Invalidate(p)
		}
	}
	if life != nil && life.AgentsAccum() != nil && !isErr && (canonical == "Write" || canonical == "Edit") {
		if p, ok := pathArgument(result.tc.Arguments); ok && p != "" {
			pattern := prompts.ExtractPattern(result.tc.Name, p, output)
			life.AgentsAccum().Record(intent, pattern, []string{p})
			if err := life.AgentsAccum().Flush(); err != nil {
				slog.Warn("failed to flush agents accumulator", "error", err)
			}
		}
	}
	for _, problem := range result.problems {
		output += "\n\n" + problem
	}
	// P1-4: post-tool attribution for mutating tools not wired through the
	// file-tool hooks (and shadow refresh after Bash). Idempotent for tools
	// that already recorded via Before/AfterFileMutate.
	if tr := s.HunkTracker(); tr != nil {
		tr.RecordToolResult(ctx, result.tc.Name, result.tc.Arguments, isErr)
	}
	output = s.NormalizeOutput(output, canonical, result.tc.ID, contextWindow)
	// Tool pipeline (stage post): the deepseek-harness tools/post-execute
	// waterfall. Registered interceptors observe and may replace the normalized
	// result before the lifecycle hooks below. An empty pipeline is a strict
	// pass-through.
	if s.pipeline != nil {
		post := &tool.ToolResult{
			Request: tool.ToolRequest{Call: result.tc, Tool: result.tool},
			Output:  output,
			IsError: isErr,
		}
		if runErr := s.pipeline.Run(tool.StagePostExecute, ctx, post.Request, post); runErr != nil {
			var sc *tool.ShortCircuit
			if errors.As(runErr, &sc) {
				if msg, scErr := sc.ToolError(); msg != "" {
					output, isErr = msg, scErr
				}
			}
		} else {
			output, isErr = post.Output, post.IsError
		}
	}
	if life != nil && life.Pipeline() != nil {
		var execErr error
		if isErr {
			execErr = fmt.Errorf("%s", output)
		}
		if result.reason == ToolReasonPermission || result.reason == ToolReasonApproval {
			execErr = errToolRefused
		}
		if toolResult := life.Pipeline().PostToolExecution(result.tc.Name, result.tc.Arguments, output, execErr); toolResult != nil {
			if toolResult.StallWarning != "" {
				output += "\n\n" + toolResult.StallWarning
			}
			if toolResult.RecoveryAction != "" && toolResult.ShouldRetry {
				output += "\n\nRecovery suggestion: " + toolResult.RecoveryAction
			}
		}
	}
	result.output, result.isErr = output, isErr
	if isErr && result.reason == ToolReasonCompleted {
		result.state = ToolStateFailed
		result.reason = ToolReasonExecutionError
	}
	return result
}

// CompleteResult owns the service-level completion contract after Session's
// domain-specific post-processing has finished.
func (s *ToolService) CompleteResult(ctx context.Context, result toolExecResult, ch chan<- StreamEvent) toolExecResult {
	output, isErr := result.output, result.isErr
	if !isErr && s.deps.permissions != nil {
		switch canonicalToolName(result.tc.Name) {
		case "Proposal", "Specify", "Design", "Plan", "Tasks", "SpecReset":
			s.deps.permissions.AdvanceSpecStage(result.tc.Name)
		case "ApproveImplementation":
			s.deps.permissions.AdvanceSpecStage(result.tc.Name)
			seeded := s.seedApprovedSpecTasks(s.deps.permissions.SpecSlug())
			cur, total := s.deps.permissions.SpecPhaseProgress()
			switch {
			case total > 0 && seeded > 0:
				output = fmt.Sprintf("Spec approved — switched to implementation (Phase %d/%d; seeded %d task(s) from tasks.md). Implement and verify one phase at a time, then call SpecAdvancePhase.", cur, total, seeded)
			case total > 0:
				output = fmt.Sprintf("Spec approved — switched to implementation (Phase %d/%d). Implement and verify one phase at a time, then call SpecAdvancePhase.", cur, total)
			default:
				output = "Spec approved — switched to implementation. Build and verify piece by piece."
			}
		}
	}
	if s.metrics != nil {
		s.metrics.Counter("tools.executed").Inc()
		if isErr {
			s.metrics.Counter("tools.errors").Inc()
		}
	}
	if s.deps.memory != nil && s.deps.memory.Enhanced() != nil {
		s.deps.memory.Enhanced().OnToolResult(result.tc.Name, result.tc.Arguments, output, isErr)
	}
	path, _ := pathArgument(result.tc.Arguments)
	hooks.ExecuteAsync(ctx, hooks.EventPostTool, map[string]interface{}{
		"tool": result.tc.Name, "output": output, "is_err": isErr, "path": path,
	})
	if s.deps.recordVerification != nil {
		s.deps.recordVerification(result.tc, output, isErr)
	}
	// Redact tool output before it reaches the user-facing stream event so
	// secrets never appear on screen (the model copy is redacted separately
	// in Session). Falls back to unchanged output when no redactor is wired.
	if s.deps.redactOutput != nil {
		output = s.deps.redactOutput(output)
	}
	emitEvent(ctx, ch, StreamEvent{
		Type:       "tool_result",
		ToolName:   result.tc.Name,
		ToolID:     result.tc.ID,
		Content:    output,
		ToolState:  result.state,
		ToolReason: result.reason,

		FileChanges: result.changes,
	})
	if result.span != nil {
		if isErr {
			result.span.SetTag("error", "true")
		}
		// Ended-event path: tool.end carries duration + categorical
		// status (result.err may be nil when post-processing flipped the
		// result to an error; the error tag above drives the status).
		oteltrace.EndSpanWithError(result.span, result.err)
	}
	result.output = output
	return result
}

// ExtractTargets returns the file targets for a tool call.
func (s *ToolService) ExtractTargets(tc types.ToolCall) []string {
	if s == nil || s.registry == nil {
		return extractTargets(tc)
	}
	if t, ok := s.registry.Get(tc.Name); ok {
		return ExtractTargetsFromSchema(t, tc)
	}
	return extractTargets(tc)
}

// EstimateBlastRadius returns a blast-radius report for a set of
// planned tool calls. Drives the "needs confirmation" prompt.
func (s *ToolService) EstimateBlastRadius(planned []planning.PlannedCall) *planning.BlastRadiusReport {
	return planning.EstimateBlastRadius(planned)
}

// ExecuteRegistered is the compatibility entry point for callers that still
// use the legacy API. Delegate to the canonical ExecuteOne/CompleteResult
// pipeline so permission, approval, context, timeout, hooks, and redaction
// cannot be bypassed.
func (s *ToolService) ExecuteRegistered(ctx context.Context, tc types.ToolCall, ch chan<- StreamEvent) (string, bool) {
	result := s.ExecuteOne(ctx, tc, nil, ch, 0, "")
	result = s.CompleteResult(ctx, result, ch)
	return result.output, result.isErr
}

// BackgroundManager returns the background sub-agent manager, or nil
// if background mode is not available.
func (s *ToolService) BackgroundManager() *tool.BackgroundAgentManager {
	if s == nil {
		return nil
	}
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	return s.bgManager
}

// Snapshots returns the configured automatic snapshot tracker.
func (s *ToolService) Snapshots() SnapshotTracker { return s.snapshots }

// snapshotBeforeWrite records the files before a run changes them for the first
// time, since they may contain work that is saved nowhere else. The tools wait
// for it. When a snapshot has failed, for example because the directory is too
// large, they do not wait again before one has worked.
func (s *ToolService) snapshotBeforeWrite(ctx context.Context, tools string) {
	if s.snapshots != nil && !s.snapshotFailed.Load() {
		s.snapshot(ctx, "before "+tools, 10*time.Second)
	}
}

func (s *ToolService) snapshot(ctx context.Context, message string, timeout time.Duration) {
	snapCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := s.snapshots.TrackCtx(snapCtx, message)
	s.snapshotFailed.Store(err != nil && ctx.Err() == nil)
	if err != nil {
		slog.Warn("snapshot failed", "error", err)
	}
}

// SetTerminalStore isolates PTYs for a host serving multiple conversations.
func (s *ToolService) SetTerminalStore(store *terminal.Store) {
	s.executionConfigMu.Lock()
	defer s.executionConfigMu.Unlock()
	s.terminals = store
}

// seedApprovedSpecTasks bridges unchecked tasks from .reflect/specs/<slug>/tasks.md
// into the session's TaskStore after ApproveImplementation succeeds, avoiding
// duplicate subjects if already seeded.
func (s *ToolService) seedApprovedSpecTasks(slug string) int {
	if s == nil || slug == "" || s.deps.tasks == nil {
		return 0
	}
	store, err := s.deps.tasks()
	if err != nil || store == nil {
		return 0
	}
	cwd := s.WorkingDir()
	if cwd == "" {
		var wdErr error
		cwd, wdErr = os.Getwd()
		if wdErr != nil {
			return 0
		}
	}
	data, err := os.ReadFile(filepath.Join(cwd, ".reflect", "specs", slug, "tasks.md")) // #nosec G304 -- active spec slug under cwd/.reflect/specs
	if err != nil {
		return 0
	}
	parsed := spec.ParseTasks(string(data))
	if len(parsed) == 0 {
		return 0
	}
	existing := make(map[string]bool)
	for _, t := range store.List() {
		existing[strings.TrimSpace(t.Subject)] = true
	}
	seeded := 0
	for _, t := range parsed {
		if t.Completed {
			continue
		}
		subject := strings.TrimSpace(t.Description)
		if subject == "" || existing[subject] {
			continue
		}
		meta := map[string]any{"spec_slug": slug}
		if t.Phase != "" {
			meta["phase"] = t.Phase
		}
		if len(t.Files) > 0 {
			meta["files"] = t.Files
		}
		store.Create(subject, fmt.Sprintf("Phase: %s (spec %s)", t.Phase, slug), "Implementing "+subject, meta)
		existing[subject] = true
		seeded++
	}
	return seeded
}
