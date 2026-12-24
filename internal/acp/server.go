// Package acp implements an Agent Client Protocol (ACP) server for reflect, exposing
// the agent over newline-delimited JSON-RPC 2.0 on stdio so editors (e.g. Zed)
// can drive it. It mirrors the framing of internal/mcp and the session-driving
// pattern of internal/daemon.
//
// Protocol pin: ACP v1 only (ProtocolVersion). The implementation is
// hand-rolled JSON-RPC — no generated SDK/schema code is vendored. A client
// requesting any other protocolVersion (including v2 preview shapes) is
// rejected gracefully at initialize; unknown/v2 methods get
// method-not-found rather than being misinterpreted.
//
// Scope: the core agent-side methods (initialize, session/new, session/load,
// session/resume, session/list, session/close, session/prompt, session/cancel), streamed session/update notifications, and
// client-routed tool approvals via session/request_permission mapped onto
// the permission engine's bool callback (allow once / reject once, plus
// session-scoped exact always outcomes). Extension-consent decisions during
// session builds bridge onto the same request (consent.go). Loading a session
// replays its messages and tool calls; resuming one does not. The client's MCP
// servers join the session's tools (mcp.go). File reads/writes use reflect's
// local tools: the client's fs and terminal methods are never called.
package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/mcp"
	"github.com/GrayCodeAI/reflect/internal/session"
	statussnapshot "github.com/GrayCodeAI/reflect/internal/status"
	"github.com/GrayCodeAI/reflect/internal/taskruntime"
)

// ProtocolVersion is the ACP protocol version this server implements.
const ProtocolVersion = 1

// SessionFactory creates a fresh, configured engine session for a new ACP session.
type SessionFactory func() (*engine.Session, error)

// Standard JSON-RPC 2.0 error codes.
const (
	errCodeParseError     = -32700
	errCodeInvalidRequest = -32600
	errCodeMethodNotFound = -32601
	errCodeInvalidParams  = -32602
	errCodeInternal       = -32603
)

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server is an ACP server bound to a single stdio peer.
type Server struct {
	factory          SessionFactory
	workspaceFactory WorkspaceFactory
	loadMCP          MCPLoader

	// store is the durable attachment service for inline image admission.
	// When nil, image prompt content is rejected as not advertised.
	store attachment.Store
	// imageCapable reports whether the deployment can admit inline image
	// prompts (store mounted and the model route supports image input).
	imageCapable bool

	mu       sync.Mutex
	sessions map[string]*acpSession
	// order tracks session creation order for FIFO eviction when the session
	// cap is exceeded (H11).
	order []string
	seq   int

	writeMu   sync.Mutex
	w         io.Writer
	stopServe context.CancelFunc

	handlers sync.WaitGroup

	pendMu       sync.Mutex
	pending      map[int]chan rpcMessage
	nextReqID    int
	disconnected chan struct{}
	watchers     chan struct{}

	// serving is true only while Serve runs; the extension-consent
	// prompter refuses to prompt otherwise (fail closed).
	serving atomic.Bool
	// consentMu guards pendingConsentSessionID, the session ID attributed
	// to consent prompts triggered by the synchronous buildSession calls
	// in sequential request dispatch (see consent.go).
	consentMu               sync.Mutex
	pendingConsentSessionID string
	// consentTimeout bounds one consent prompt; zero means
	// defaultExtensionConsentTimeout. Tests override it.
	consentTimeout time.Duration
}

// maxACPSessions bounds how many sessions are kept alive at once. ACP is a
// long-lived stdio peer that can open many sessions; without a cap (and
// teardown on disconnect) the map grows unboundedly (H11).
const maxACPSessions = 64

type acpSession struct {
	sess     *engine.Session
	cancel   context.CancelFunc
	turnDone <-chan struct{}
	retired  chan struct{}
	lock     *session.LockFile
	record   *session.Session
	mcp      []MCPServer
}

// NewServer creates an ACP server that builds sessions via factory.
func NewServer(factory SessionFactory) *Server {
	return &Server{
		factory:      factory,
		sessions:     make(map[string]*acpSession),
		pending:      make(map[int]chan rpcMessage),
		disconnected: make(chan struct{}),
		watchers:     make(chan struct{}, maxACPSessions),
	}
}

// SetAttachmentStore mounts the durable attachment service used for inline
// image admission, and recomputes image-prompt capability from the store.
// modelSupportsImage gates the capability on the active model route.
func (s *Server) SetAttachmentStore(store attachment.Store, modelSupportsImage bool) {
	s.store = store
	s.imageCapable = SupportsAcpImagePrompts(store, modelSupportsImage)
}

// ServeStdio runs the server on stdin/stdout until ctx is cancelled or EOF.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Serve(ctx, os.Stdin, os.Stdout)
}

// Serve runs the ACP server reading from r and writing to w. A reader
// goroutine scans lines, answers parse errors, and routes responses to
// server-initiated requests (e.g. permission and consent prompts) straight
// to their waiters; requests flow over a channel to the dispatch loop
// below. Splitting the reader matters because session builds run inline in
// dispatch and may block in a consent prompt: the client's reply must be
// read and routed while the build is still waiting for it — a single
// loop-owns-the-reader design deadlocks into the prompt timeout there.
// session/prompt is long-running and may issue server->client permission
// requests mid-stream, so it runs on its own goroutine. Other methods are
// quick and run inline in dispatch order, which also preserves request
// ordering (e.g. session/new before a session/prompt that references it).
// On cancellation, closable stream endpoints are closed so a blocked read
// or write cannot hold session leases.
//
// While serving, the extension-consent prompter is installed process-wide
// (restoring the previous default on exit) so capability changes detected
// during session builds ask the client via session/request_permission
// instead of silently withholding the extension (see consent.go).
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.w, s.stopServe = w, cancel
	stop := context.AfterFunc(ctx, func() {
		if closer, ok := r.(io.Closer); ok {
			_ = closer.Close()
		}
		if closer, ok := w.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	defer stop()
	prevConsentPrompter := extensionconsent.DefaultPrompter()
	extensionconsent.SetDefaultPrompter(s.extensionConsentPrompter())
	s.serving.Store(true)
	defer func() {
		s.serving.Store(false)
		extensionconsent.SetDefaultPrompter(prevConsentPrompter)
	}()
	defer func() {
		close(s.disconnected)
		s.handlers.Wait()
		s.teardown()
	}()

	requests := make(chan rpcMessage)
	readErr := make(chan error, 1)
	go func() {
		defer close(requests)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
		for scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			var msg rpcMessage
			if err := json.Unmarshal(line, &msg); err != nil {
				// JSON-RPC requires id:null on a parse error.
				s.writeMessage(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: errCodeParseError, Message: "parse error"}})
				continue
			}
			// A message with no method but with a result/error is a response
			// to a server-initiated request (e.g. session/request_permission).
			// Route it immediately, even while dispatch below is blocked in a
			// handler (session build consent prompt) waiting on that reply.
			if msg.Method == "" && (msg.Result != nil || msg.Error != nil) {
				s.routeResponse(msg)
				continue
			}
			select {
			case requests <- msg:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			readErr <- err
		}
	}()

	for msg := range requests {
		if msg.Method == "session/prompt" {
			// Reserve the session before reading cancel or another prompt.
			run := s.beginPrompt(ctx, msg)
			if run != nil {
				s.handlers.Go(run)
			}
		} else {
			s.handle(ctx, msg)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case err := <-readErr:
		if err != nil {
			return fmt.Errorf("acp: read error: %w", err)
		}
	default:
	}
	return nil // clean EOF
}

// handleInitialize negotiates the pinned ACP v1 protocol. Clients that
// request any other version (for example a v2 preview client) are rejected
// with invalid-params instead of being silently served v1 shapes. Clients
// that omit protocolVersion (older/internal callers) get the v1 reply.
func (s *Server) handleInitialize(msg rpcMessage) {
	var p struct {
		ProtocolVersion *float64 `json:"protocolVersion"`
	}
	if len(msg.Params) > 0 {
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			s.writeError(msg.ID, errCodeInvalidParams, "unsupported ACP protocolVersion")
			return
		}
		if p.ProtocolVersion != nil && *p.ProtocolVersion != float64(ProtocolVersion) {
			s.writeError(msg.ID, errCodeInvalidParams,
				fmt.Sprintf("unsupported ACP protocol version %v: reflect implements ACP v%d", *p.ProtocolVersion, ProtocolVersion))
			return
		}
	}
	s.reply(msg.ID, map[string]any{
		"protocolVersion": ProtocolVersion,
		"agentCapabilities": map[string]any{
			"loadSession":  true,
			"listSessions": true,
			"promptCapabilities": map[string]any{
				"image": s.imageCapable,
				"audio": false,
			},
			"mcpCapabilities": map[string]any{
				"http": s.loadMCP != nil,
				"sse":  s.loadMCP != nil,
			},
			"sessionCapabilities": map[string]any{
				"list":   map[string]any{},
				"resume": map[string]any{},
				"close":  map[string]any{},
			},
		},
		"agentInfo": map[string]any{"name": "reflect", "title": "Reflect", "version": mcp.ClientVersion()},
		// No authenticate method is offered; authMethods must still be
		// present (empty) for spec-shaped clients.
		"authMethods": []any{},
		// Reflect control-plane metadata for IDE clients that want it.
		"reflectCapabilities": map[string]any{
			"workModes": []string{"plan", "act", "review"},
			// Reflect has no local OS/container sandbox runtime. These are the
			// only isolation choices the ACP surface can actually honor.
			"isolation":       []string{"none", "worktree"},
			"folderTrust":     true,
			"lazyTools":       true,
			"autoCommit":      true,
			"spawnController": true,
		},
	})
}

func (s *Server) handle(ctx context.Context, msg rpcMessage) {
	switch msg.Method {
	case "initialize":
		s.handleInitialize(msg)
	case "session/new":
		s.handleSessionNew(msg)
	case "session/load":
		s.handleSessionLoad(msg)
	case "session/resume":
		s.handleSessionResume(msg)
	case "session/list":
		s.handleSessionList(msg)
	case "session/setMode", "session/set_mode":
		// session/set_mode is the ACP v1 wire name (params modeId);
		// session/setMode is reflect's internal alias. Both are accepted.
		s.handleSetMode(msg)
	case "session/close":
		s.handleCloseSession(msg)
	case "session/watchEvents":
		select {
		case s.watchers <- struct{}{}:
			s.handlers.Go(func() {
				defer func() { <-s.watchers }()
				s.handleWatchEvents(ctx, msg)
			})
		default:
			s.writeError(msg.ID, errCodeInvalidRequest, "too many pending journal reads")
		}
	case "session/events":
		s.handleEvents(msg)
	case "session/setWorkspace":
		s.handleSetWorkspace(msg)
	case "session/status":
		s.handleStatus(msg)
	case "session/prompt":
		s.handlePrompt(ctx, msg)
	case "session/cancel":
		s.handleCancel(msg)
	default:
		if len(msg.ID) > 0 {
			s.writeError(msg.ID, errCodeMethodNotFound, "method not found: "+msg.Method)
		}
	}
}

type setModeParams struct {
	SessionID string `json:"sessionId"`
	Mode      string `json:"mode"`
	// ModeID is the ACP v1 field name for session/set_mode.
	ModeID string `json:"modeId"`
}

func (p setModeParams) mode() string {
	if p.Mode != "" {
		return p.Mode
	}
	return p.ModeID
}

// handleSetMode switches the session's work mode (plan|act|review).
func (s *Server) handleSetMode(msg rpcMessage) {
	var p setModeParams
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid params")
		return
	}
	as := s.lookupSession(p.SessionID)
	if as == nil {
		s.writeError(msg.ID, errCodeInvalidParams, "unknown sessionId")
		return
	}
	s.mu.Lock()
	busy := as.cancel != nil
	s.mu.Unlock()
	if busy {
		s.writeError(msg.ID, errCodeInvalidParams, "session has an active prompt")
		return
	}
	oldMode := as.sess.WorkMode()
	if err := as.sess.SetWorkMode(engine.WorkMode(p.mode())); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, err.Error())
		return
	}
	if err := as.persist(); err != nil {
		_ = as.sess.SetWorkMode(oldMode)
		s.writeError(msg.ID, errCodeInternal, "save session mode: "+err.Error())
		return
	}
	s.reply(msg.ID, map[string]any{
		"sessionId": p.SessionID,
		"workMode":  string(as.sess.WorkMode()),
	})
	// ACP v1: notify the client of the mode change via session/update.
	s.sessionUpdate(p.SessionID, map[string]any{
		"sessionUpdate": "current_mode_update",
		"currentModeId": string(as.sess.WorkMode()),
	})
}

type statusParams struct {
	SessionID string `json:"sessionId"`
}

// handleStatus returns the control-plane snapshot for a session.
func (s *Server) handleStatus(msg rpcMessage) {
	var p statusParams
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid params")
		return
	}
	as := s.lookupSession(p.SessionID)
	if as == nil {
		s.writeError(msg.ID, errCodeInvalidParams, "unknown sessionId")
		return
	}
	snapshot := statussnapshot.New()
	snapshot.SessionID = p.SessionID
	snapshot.Workspace = as.sess.WorkingDir()
	snapshot.Provider = as.sess.Provider()
	snapshot.Model = as.sess.Model()
	snapshot.Permission.SecretRedacted = true
	snapshot.MCP.State = "configured"
	if len(as.mcp) > 0 {
		snapshot.MCP.State = "client_supplied"
	}
	snapshot.Skills.State = "session_visible"
	// The registry belongs to this engine session and its delegated agents.
	// A durable child record or an ACP mount does not imply a running turn.
	if bg := as.sess.Tools().BackgroundManager(); bg != nil {
		for _, task := range bg.Registry().List() {
			if task.Kind != taskruntime.KindAgent || task.Status != taskruntime.StatusRunning {
				continue
			}
			mode, _ := agentcontracts.ParseSubagentType(task.Request.SubagentType)
			row := statussnapshot.SubagentStatus{ID: task.ID, State: string(task.Status), Mode: string(mode)}
			if task.Request.ParentSession == p.SessionID {
				row.ParentID = p.SessionID
			}
			snapshot.Subagents = append(snapshot.Subagents, row)
		}
		slices.SortFunc(snapshot.Subagents, func(a, b statussnapshot.SubagentStatus) int {
			return strings.Compare(a.ID, b.ID)
		})
	}
	s.reply(msg.ID, map[string]any{
		"sessionId":  p.SessionID,
		"workMode":   string(as.sess.WorkMode()),
		"autoCommit": as.sess.AutoCommit(),
		"messages":   as.sess.MessageCount(),
		"snapshot":   snapshot,
		"cwd":        snapshot.Workspace,
		"model":      snapshot.Model,
		"provider":   snapshot.Provider,
	})
}

// lookupSession returns the acpSession for id, or nil.
func (s *Server) lookupSession(id string) *acpSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Server) handleSessionNew(msg rpcMessage) {
	var p workspaceParams
	if len(msg.Params) != 0 && json.Unmarshal(msg.Params, &p) != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid workspace parameters")
		return
	}
	// Mint the ID before building so consent prompts triggered during the
	// build can be attributed to this session (pending consent session);
	// the ID is consumed even if the build then fails.
	id := s.newID()
	sess, err := s.buildSessionForConsent(id, p.CWD)
	if err != nil {
		s.writeError(msg.ID, errCodeInternal, "session creation failed: "+err.Error())
		return
	}
	var record *session.Session
	if s.workspaceFactory != nil {
		record = &session.Session{ID: id}
	}
	problems := s.addClientMCP(sess, p.McpServers)
	as := s.bindSession(id, sess, record)
	as.mcp = p.McpServers
	if record != nil {
		as.lock, err = lockSession(id)
		if err != nil {
			s.writeError(msg.ID, errCodeInternal, err.Error())
			return
		}
	}
	if err := s.register(id, as); err != nil {
		as.lock.Release()
		s.writeError(msg.ID, errCodeInternal, err.Error())
		return
	}
	if err := as.persist(); err != nil {
		s.mu.Lock()
		delete(s.sessions, id)
		as.lock.Release()
		s.order = s.order[:len(s.order)-1]
		s.mu.Unlock()
		s.writeError(msg.ID, errCodeInternal, "save session: "+err.Error())
		return
	}

	s.reply(msg.ID, map[string]any{
		"sessionId": id,
		"modes":     sessionModes(sess),
		// Reflect extensions (ignored by clients that only read sessionId).
		"reflect": map[string]any{
			"workMode":   string(sess.WorkMode()),
			"autoCommit": sess.AutoCommit(),
		},
	})
	s.reportMCP(id, problems)
}

type loadSessionParams struct {
	SessionID string `json:"sessionId"`
	// CWD is where the client wants the session to work. Empty keeps the
	// folder it was saved with.
	CWD        string      `json:"cwd,omitempty"`
	McpServers []MCPServer `json:"mcpServers,omitempty"`
}

func (s *Server) handleSessionLoad(msg rpcMessage) { s.openSession(msg, true) }

func (s *Server) handleSessionResume(msg rpcMessage) { s.openSession(msg, false) }

// openSession mounts a stored session. With replay it also streams the
// conversation to the client.
func (s *Server) openSession(msg rpcMessage, replay bool) {
	var p loadSessionParams
	if err := json.Unmarshal(msg.Params, &p); err != nil || p.SessionID == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid or missing sessionId")
		return
	}

	if as := s.lookupSession(p.SessionID); as != nil {
		as, code, err := s.moveSession(p.SessionID, p.CWD)
		if err != nil {
			s.writeError(msg.ID, code, err.Error())
			return
		}
		if replay {
			s.replayHistory(p.SessionID, as.sess, session.FromRuntimeMessages(as.sess.RawMessages()))
		}
		s.replyLoaded(msg.ID, p.SessionID, as.sess)
		return
	}
	var lock *session.LockFile
	if s.workspaceFactory != nil {
		l, err := lockSession(p.SessionID)
		if err != nil {
			s.writeError(msg.ID, errCodeInvalidParams, err.Error())
			return
		}
		lock = l
		defer func() { lock.Release() }()
	}

	// 1. Load persisted session
	persisted, err := session.Load(p.SessionID)
	if err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, fmt.Sprintf("session %q not found: %v", p.SessionID, err))
		return
	}
	if err := persisted.CheckWorkspace(nil); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, err.Error())
		return
	}

	cwd := persisted.CWD
	if p.CWD != "" {
		cwd = p.CWD
	}
	sess, err := s.buildSessionForConsent(p.SessionID, cwd)
	if err != nil {
		s.writeError(msg.ID, errCodeInternal, "failed to construct session: "+err.Error())
		return
	}
	sess.RestoreSpendUSD(persisted.SpentUSD)
	sess.RestoreTokenCounts(persisted.PromptTokens, persisted.CompletionTokens, persisted.CacheReadTokens, persisted.CacheWriteTokens)
	if persisted.WorkMode != "" {
		if err := sess.SetWorkMode(engine.WorkMode(persisted.WorkMode)); err != nil {
			s.writeError(msg.ID, errCodeInvalidParams, "invalid saved work mode: "+err.Error())
			return
		}
	}
	if err := sess.RestoreConversation(session.ToRuntimeMessages(persisted.Messages), persisted.Events); err != nil {
		s.writeError(msg.ID, errCodeInternal, "restore session: "+err.Error())
		return
	}
	var record *session.Session
	if s.workspaceFactory != nil {
		record = persisted
	}
	problems := s.addClientMCP(sess, p.McpServers)
	as := s.bindSession(p.SessionID, sess, record)
	as.lock, as.mcp = lock, p.McpServers
	if err := s.register(p.SessionID, as); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, err.Error())
		return
	}

	lock = nil // the mounted session owns the lease
	// ACP v1: replay the loaded conversation as session/update
	// notifications before responding, so the client can rebuild its view.
	if replay {
		s.replayHistory(p.SessionID, sess, persisted.Messages)
	}
	s.replyLoaded(msg.ID, p.SessionID, sess)
	s.reportMCP(p.SessionID, problems)
}

func (s *Server) replyLoaded(id json.RawMessage, sessionID string, sess *engine.Session) {
	s.reply(id, map[string]any{
		"sessionId": sessionID, "model": sess.Model(),
		"modes":        sessionModes(sess),
		"messageCount": sess.MessageCount(), "status": "ready",
	})
}

func (s *Server) handleSessionList(msg rpcMessage) {
	var p struct {
		CWD string `json:"cwd"`
	}
	if len(msg.Params) != 0 && json.Unmarshal(msg.Params, &p) != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid params")
		return
	}
	here := p.CWD
	if path, err := resolveWorkspace(p.CWD); p.CWD != "" && err == nil {
		here = path // sessions are saved with symlinks resolved
	}
	list, err := session.List()
	if err != nil {
		s.writeError(msg.ID, errCodeInternal, "failed to list sessions: "+err.Error())
		return
	}

	summaries := make([]SessionSummary, 0, len(list))
	for _, e := range list {
		if p.CWD != "" && e.CWD != here && e.CWD != p.CWD {
			continue
		}
		title := e.Name
		if title == "" {
			title = e.Preview
		}
		summaries = append(summaries, SessionSummary{
			SessionID: e.ID,
			Title:     title,
			Name:      e.Name,
			ID:        e.ID,
			Preview:   e.Preview,
			CWD:       e.CWD,
			UpdatedAt: e.UpdatedAt.Format(time.RFC3339),
		})
	}

	s.reply(msg.ID, map[string]any{
		"sessions": summaries,
	})
}

// teardown cancels and releases every session. It is called when Serve exits
// (disconnect or context cancellation).
func (s *Server) teardown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, as := range s.sessions {
		if as != nil && as.cancel != nil {
			as.cancel()
		}
		as.retire()
		as.lock.Release()
		delete(s.sessions, id)
	}
	s.order = nil
}

type promptParams struct {
	SessionID string            `json:"sessionId"`
	Prompt    []AcpContentBlock `json:"prompt"`
}

func (s *Server) handlePrompt(ctx context.Context, msg rpcMessage) {
	if run := s.beginPrompt(ctx, msg); run != nil {
		run()
	}
}

func (s *Server) beginPrompt(ctx context.Context, msg rpcMessage) func() {
	var p promptParams
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "invalid params")
		return nil
	}
	s.mu.Lock()
	as := s.sessions[p.SessionID]
	if as == nil || as.cancel != nil {
		s.mu.Unlock()
		if as == nil {
			s.writeError(msg.ID, errCodeInvalidParams, "unknown sessionId")
		} else {
			s.writeError(msg.ID, errCodeInvalidParams, "session has an active prompt")
		}
		return nil
	}
	turnCtx, cancel := context.WithCancel(ctx)
	as.cancel = cancel
	as.turnDone = turnCtx.Done()
	s.mu.Unlock()
	return func() {
		defer cancel()
		code, message, reason := s.runPrompt(turnCtx, as, p)
		s.mu.Lock()
		as.cancel = nil
		as.turnDone = nil
		s.mu.Unlock()
		if code != 0 {
			s.writeError(msg.ID, code, message)
			return
		}
		s.reply(msg.ID, map[string]any{"stopReason": reason})
	}
}

func (s *Server) runPrompt(turnCtx context.Context, as *acpSession, p promptParams) (int, string, string) {
	// Admit the untrusted prompt into durable, ordered core content before
	// any user message is queued. Images are validated and durably committed
	// to the store first; the session spine is appended only after admission
	// returns, so no late message races a persisted image.
	content, err := AdmitAcpPrompt(turnCtx, s.store, p.Prompt, s.imageCapable, turnCtx.Done())
	if err != nil {
		if ce, ok := asContentError(err); ok {
			code := errCodeInternal
			if ce.Kind == FailureInvalid {
				code = errCodeInvalidParams
			}
			return code, ce.Msg, ""
		}
		return errCodeInternal, "prompt admission failed: " + err.Error(), ""
	}

	// Append admitted content to the session spine. Consecutive text blocks
	// coalesce into a single user message (matching the text-only path);
	// image references are re-read and attached via the engine's multimodal
	// path, flushing pending text first so wire order is preserved.
	var pendingText string
	flushText := func() {
		if pendingText == "" {
			return
		}
		as.sess.AddUser(pendingText)
		pendingText = ""
	}
	for _, block := range content {
		switch {
		case block.Type == "text":
			pendingText += block.Text
		case block.Type == "image" && block.Attachment != nil && s.store != nil:
			flushText()
			stored, rerr := s.store.ReadImage(turnCtx, *block.Attachment)
			if rerr != nil {
				return errCodeInternal, "prompt image unavailable: " + rerr.Error(), ""
			}
			as.sess.AddUserWithAttachment("", base64.StdEncoding.EncodeToString(stored.Data), string(stored.Ref.MediaType))
		}
	}
	flushText()

	events, err := as.sess.Stream(turnCtx)
	if err != nil {
		return errCodeInternal, "stream failed: " + err.Error(), ""
	}

	reason := engine.StopEndTurn
	var failure string
	for ev := range events {
		switch ev.Type {
		case "content":
			s.sessionUpdate(p.SessionID, textChunk("agent_message_chunk", ev.Content))
		case "thinking":
			s.sessionUpdate(p.SessionID, textChunk("agent_thought_chunk", ev.Content))
		case "tool_use":
			s.sessionUpdate(p.SessionID, toolCall(ev.ToolID, ev.ToolName, ev.Content, "in_progress", as.sess.WorkingDir(), ev.ToolInput))
		case "tool_result":
			s.sessionUpdate(p.SessionID, map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    ev.ToolID,
				"status":        toolCallStatus(ev.ToolState),
				"content":       toolOutput(ev.Content),
			})
		case "error":
			failure = ev.Content
		case "done":
			reason = ev.StopReason
		}
	}
	// Cancelling makes the provider call fail, but the client asked for it.
	if turnCtx.Err() != nil {
		reason, failure = engine.StopCancelled, ""
	}
	stopReason := acpStopReason(reason)

	if failure == "" && reason == engine.StopEndTurn && as.record != nil && as.record.Name == "" {
		if title, titleErr := as.sess.GenerateTitle(turnCtx); titleErr == nil {
			as.record.Name = title
			s.sessionUpdate(p.SessionID, map[string]any{"sessionUpdate": "session_info_update", "title": title})
		}
	}
	if err := as.persist(); err != nil {
		return errCodeInternal, "save session: " + err.Error(), ""
	}
	if failure != "" {
		// Not "refusal": that tells the client the model declined and the
		// prompt won't be part of the conversation.
		return errCodeInternal, failure, ""
	}
	return 0, "", stopReason
}

type cancelParams struct {
	SessionID string `json:"sessionId"`
}

func (s *Server) handleCancel(msg rpcMessage) {
	var p cancelParams
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return // notification: no response
	}
	s.mu.Lock()
	if as, ok := s.sessions[p.SessionID]; ok && as.cancel != nil {
		as.cancel()
	}
	s.mu.Unlock()
	// session/cancel is a notification in ACP v1, but some clients send it
	// with an id; acknowledge those instead of leaving the caller hanging.
	if len(msg.ID) > 0 {
		s.reply(msg.ID, map[string]any{})
	}
}

// toolCallKind maps a reflect tool name to the ACP ToolCall kind enum
// (read | edit | delete | execute | fetch | other).
func toolCallKind(toolName string) string {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read", "glob", "grep", "ls", "codesearch", "outline", "fuzzyfind", "codematch", "codegraph", "impact":
		return "read"
	case "write", "edit", "multiedit", "structurededit", "patch", "notebookedit", "atomicmultiedit", "organizeimports":
		return "edit"
	case "delete":
		return "delete"
	case "bash", "powershell", "agent", "taskrun", "terminalcreate", "terminalsend", "terminalkill":
		return "execute"
	case "webfetch", "websearch", "browser", "download", "agenticfetch":
		return "fetch"
	default:
		return "other"
	}
}

// toolCallStatus maps an engine terminal tool state to the ACP ToolCall
// status enum (pending | in_progress | completed | failed).
func toolCallStatus(state engine.ToolState) string {
	switch state {
	case engine.ToolStateFailed, engine.ToolStateCancelled, engine.ToolStateTimedOut:
		return "failed"
	default:
		return "completed"
	}
}

// permissionFnFor returns a PermissionFn that asks the ACP client to approve a
// tool call via session/request_permission, falling back to denial on timeout.
//
// Mapping onto the permission engine API: the engine's callback is bool-only
// (allow once / deny this once), so allow_always/reject_always are honored by
// recording a session-scoped exact remembered rule for this tool+identity
// (PermissionService.RememberSessionExact, consulted by the engine's single
// remembered-rule store on later calls) when the client selects them. The
// scope is deliberately the exact identity for this session only — narrower
// than a persistent project rule — and the store sits after the governance,
// never-allow, and destructive fail-closed stages, so allow_always cannot
// override those. toolName/identity ride along as reflect extensions next to
// the spec-shaped toolCall/options.
func (s *Server) permissionFnFor(sessionID string, permsvc *engine.PermissionService) func(safety.PermissionRequest) {
	return func(req safety.PermissionRequest) {
		allowed, always := s.requestPermissionOutcome(req.Context, permissionRequestParams(sessionID, req))
		if always && permsvc != nil {
			// Best-effort only: a failed remember degrades to allow-once
			// for this call (the bool below still honors the selection).
			permsvc.RememberSessionExact(req.ToolName, req.Identity, allowed)
		}
		if req.Response != nil {
			req.Response <- allowed
		}
	}
}

// permissionRequestParams builds the ACP v1 session/request_permission
// params for one engine PermissionRequest.
func permissionRequestParams(sessionID string, req safety.PermissionRequest) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"toolName":  req.ToolName,
		"identity":  req.Identity,
		"toolCall": map[string]any{
			"toolCallId": req.ToolID,
			"title":      req.Summary,
			"kind":       toolCallKind(req.ToolName),
			"status":     "pending",
		},
		"options": []any{
			map[string]any{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			map[string]any{"optionId": "allow_always", "name": "Allow always (this session, exact call)", "kind": "allow_always"},
			map[string]any{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
			map[string]any{"optionId": "reject_always", "name": "Reject always (this session, exact call)", "kind": "reject_always"},
		},
	}
}

type permissionResult struct {
	Outcome struct {
		Outcome  string `json:"outcome"`
		OptionID string `json:"optionId"`
	} `json:"outcome"`
}

// permissionAllowed reports whether a session/request_permission response
// selects our "allow" option. Cancelled outcomes, RPC errors, and malformed
// results all deny (fail closed).
func permissionAllowed(resp rpcMessage) bool {
	allowed, _ := permissionOutcome(resp)
	return allowed
}

// permissionOutcome parses a session/request_permission response into
// (allowed, always): allow/allow_always select allowed=true, with always
// marking the *_always options; reject/reject_always select false (always
// marks session-scoped exact denial). Anything else fails closed.
func permissionOutcome(resp rpcMessage) (allowed, always bool) {
	if resp.Error != nil || resp.Result == nil {
		return false, false
	}
	var pr permissionResult
	if err := json.Unmarshal(resp.Result, &pr); err != nil {
		return false, false
	}
	if pr.Outcome.Outcome != "selected" {
		return false, false
	}
	switch pr.Outcome.OptionID {
	case "allow":
		return true, false
	case "allow_always":
		return true, true
	case "reject":
		return false, false
	case "reject_always":
		return false, true
	default:
		return false, false
	}
}

// requestPermission issues a server->client session/request_permission request
// and blocks for the reply. Returns true only on an explicit "allow" selection.
func (s *Server) requestPermission(ctx context.Context, params map[string]any) bool {
	allowed, _ := s.requestPermissionOutcome(ctx, params)
	return allowed
}

// requestPermissionOutcome is requestPermission plus the always flag.
func (s *Server) requestPermissionOutcome(ctx context.Context, params map[string]any) (allowed, always bool) {
	resp, ok := s.callContext(ctx, "session/request_permission", params, 5*time.Minute)
	if !ok {
		return false, false
	}
	return permissionOutcome(resp)
}

// call sends a server-initiated JSON-RPC request and waits for the response.
func (s *Server) callContext(ctx context.Context, method string, params any, timeout time.Duration) (rpcMessage, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return rpcMessage{}, false
	}
	turnDone := s.turnDone(params)
	s.pendMu.Lock()
	s.nextReqID++
	id := s.nextReqID
	ch := make(chan rpcMessage, 1)
	s.pending[id] = ch
	s.pendMu.Unlock()

	defer func() {
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
	}()

	rawID, _ := json.Marshal(id)
	s.writeMessage(rpcMessage{JSONRPC: "2.0", ID: rawID, Method: method, Params: mustRaw(params)})

	select {
	case resp := <-ch:
		return resp, ctx.Err() == nil
	case <-ctx.Done():
		return rpcMessage{}, false
	case <-turnDone:
		return rpcMessage{}, false
	case <-s.disconnected:
		return rpcMessage{}, false
	case <-time.After(timeout):
		return rpcMessage{}, false
	}
}

func (s *Server) routeResponse(msg rpcMessage) {
	var id int
	if err := json.Unmarshal(msg.ID, &id); err != nil {
		return
	}
	s.pendMu.Lock()
	ch, ok := s.pending[id]
	s.pendMu.Unlock()
	if ok {
		select {
		case ch <- msg:
		default:
		}
	}
}

// ---- JSON-RPC write helpers ----

func (s *Server) reply(id json.RawMessage, result any) {
	if len(id) == 0 {
		return // notification: no reply expected
	}
	s.writeMessage(rpcMessage{JSONRPC: "2.0", ID: id, Result: mustRaw(result)})
}

func (s *Server) writeError(id json.RawMessage, code int, message string) {
	s.writeMessage(rpcMessage{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}})
}

func (s *Server) sessionUpdate(sessionID string, update map[string]any) {
	s.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		Method:  "session/update",
		Params:  mustRaw(map[string]any{"sessionId": sessionID, "update": update}),
	})
}

func (s *Server) writeMessage(m rpcMessage) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.w.Write(append(b, '\n')); err != nil && s.stopServe != nil {
		s.stopServe()
	}
}

func mustRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}
