// Package acp implements an Agent Client Protocol (ACP) server for reflect, exposing
// the agent over newline-delimited JSON-RPC 2.0 on stdio so editors (e.g. Zed)
// can drive it. It mirrors the framing of internal/mcp and the session-driving
// pattern of internal/daemon.
//
// Protocol pin: ACP v1 only (ProtocolVersion). The implementation is
// hand-rolled JSON-RPC — no generated SDK/schema code is vendored. A client
// that asks for another version is told that this server speaks v1, as the
// protocol requires, and decides itself whether to go on; unknown/v2 methods
// get method-not-found rather than being misinterpreted.
//
// Scope: the agent-side methods for sessions (new, load, resume, list, close,
// delete, set_title, set_mode, set_config_option), prompts and cancelling,
// streamed session/update notifications, and client-routed tool approvals via
// session/request_permission mapped onto the permission engine's bool callback
// (allow once / reject once, plus session-scoped exact always outcomes).
// Extension-consent decisions during session builds bridge onto the same
// request (consent.go). A model's questions become forms (questions.go).
// Loading a session replays its messages and tool calls; resuming one does
// not. A running turn is saved as it goes, so a killed server loses little.
// The client's MCP servers join the session's tools (mcp.go). File
// reads/writes use reflect's local tools: the client's fs and terminal methods
// are never called.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/reflecterr"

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

	// errCodeResourceNotFound is ACP's code for a session it doesn't know.
	errCodeResourceNotFound = -32002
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
	Data    any    `json:"data,omitempty"`
}

// Server is an ACP server bound to a single stdio peer.
type Server struct {
	factory          SessionFactory
	workspaceFactory WorkspaceFactory
	loadMCP          MCPLoader
	models           ModelSource

	// clientForms means the client can show a form (ACP elicitation).
	clientForms atomic.Bool
	// clientNotices means the client shows notices (ACP session.notices).
	clientNotices atomic.Bool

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
	prompt   json.RawMessage // ID of the request that started the turn
	turnDone <-chan struct{}
	retired  chan struct{}
	lock     *session.LockFile
	mcp      []MCPServer
	calls    sessionCalls

	// Guarded by the server's mutex: the model to use once the running turn
	// ends, what stops a title request, and whether this is on its way out.
	nextModel *Model
	stopTitle context.CancelFunc
	leaving   bool
	// work counts the prompts that are not completely done; see settle.
	work sync.WaitGroup

	// mu guards what is saved.
	mu     sync.Mutex
	record *session.Session
	// modelErr says why the model chosen for this session can't be used.
	modelErr error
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
		lines := bufio.NewReader(r)
		for {
			line, cut, err := readLine(lines, maxMessageBytes)
			var msg rpcMessage
			switch {
			case cut:
				s.writeError(messageID(line), errCodeInvalidRequest, fmt.Sprintf("the message is longer than %d MiB", maxMessageBytes>>20))
			case len(line) == 0:
			case json.Unmarshal(line, &msg) != nil:
				// JSON-RPC requires id:null on a parse error.
				s.writeError(json.RawMessage("null"), errCodeParseError, "parse error")
			case msg.Method == "" && (msg.Result != nil || msg.Error != nil):
				// A message with no method but with a result/error is a response
				// to a server-initiated request (e.g. session/request_permission).
				// Route it immediately, even while dispatch below is blocked in a
				// handler (session build consent prompt) waiting on that reply.
				s.routeResponse(msg)
			default:
				select {
				case requests <- msg:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr <- err
				}
				return
			}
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

// maxMessageBytes has room for the most pictures one prompt may carry
// (attachment.DefaultLimits), in base64, and for 8 MiB of text.
const maxMessageBytes = 64 << 20

// readLine returns the next line without its end. Of a line longer than limit
// it returns only the start and skips the rest.
func readLine(r *bufio.Reader, limit int) (line []byte, cut bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		switch {
		case cut:
		case len(line)+len(part) > limit:
			line, cut = line[:min(len(line), 4096)], true
		default:
			line = append(line, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return bytes.TrimRight(line, "\r\n"), cut, err
		}
	}
}

// messageID finds the ID in the start of a message, or returns null.
func messageID(start []byte) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(start))
	if open, err := decoder.Token(); err == nil && open == json.Delim('{') {
		for {
			key, err := decoder.Token()
			var value json.RawMessage
			if err != nil || decoder.Decode(&value) != nil {
				break
			}
			if key == "id" {
				return value
			}
		}
	}
	return json.RawMessage("null")
}

// handleInitialize answers with ACP v1 whatever version the client asks for:
// the protocol has the agent name the latest version it supports, and leaves
// it to the client to disconnect.
func (s *Server) handleInitialize(msg rpcMessage) {
	var p struct {
		ProtocolVersion    *float64        `json:"protocolVersion"`
		ClientCapabilities json.RawMessage `json:"clientCapabilities"`
	}
	if len(msg.Params) > 0 && json.Unmarshal(msg.Params, &p) != nil {
		s.writeError(msg.ID, errCodeInvalidParams, "protocolVersion must be a number")
		return
	}
	var client struct {
		Elicitation struct {
			Form *struct{} `json:"form"`
		} `json:"elicitation"`
		Session struct {
			Notices *struct{} `json:"notices"`
		} `json:"session"`
	}
	known := json.Unmarshal(p.ClientCapabilities, &client) == nil
	s.clientForms.Store(known && client.Elicitation.Form != nil)
	s.clientNotices.Store(known && client.Session.Notices != nil)
	meta := map[string]any{}
	if s.imageCapable {
		// The key Qwen Code uses: clients leave out pictures over the limit.
		limits := s.store.ImageLimits()
		meta["imageCapability"] = map[string]any{"maxBytes": limits.MaxImageBytes, "maxImagesPerTurn": limits.MaxImagesPerMessage}
	}
	s.reply(msg.ID, map[string]any{
		"protocolVersion": ProtocolVersion,
		"agentCapabilities": map[string]any{
			"_meta":        meta,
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
				"delete": map[string]any{},
				"title":  map[string]any{},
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
	case "session/set_config_option":
		s.handleSetConfigOption(msg)
	case "session/set_title":
		s.handleSetTitle(msg)
	case "session/close":
		s.handleCloseSession(msg)
	case "session/delete":
		s.handleDeleteSession(msg)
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
	case "$/cancel_request":
		s.handleCancelRequest(msg)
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
		s.writeUnknownSession(msg.ID, p.SessionID)
		return
	}
	if err := s.setMode(as, engine.WorkMode(p.mode())); err != nil {
		code := errCodeInternal
		if errors.Is(err, errInvalidOption) {
			code = errCodeInvalidParams
		}
		s.writeError(msg.ID, code, err.Error())
		return
	}
	mode := as.sess.WorkMode()
	s.reply(msg.ID, map[string]any{"sessionId": p.SessionID, "workMode": string(mode)})
	s.modeChanged(p.SessionID, mode)
	s.optionsChanged(p.SessionID, as)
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
		s.writeUnknownSession(msg.ID, p.SessionID)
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
		"sessionId":     id,
		"modes":         sessionModes(sess),
		"configOptions": s.configOptions(as),
		// Reflect extensions (ignored by clients that only read sessionId).
		"reflect": map[string]any{
			"workMode":   string(sess.WorkMode()),
			"autoCommit": sess.AutoCommit(),
		},
	})
	s.reportLimits(id, p.CWD, problems)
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
		s.replyLoaded(msg.ID, p.SessionID, as)
		return
	}
	var lock *session.LockFile
	if s.workspaceFactory != nil {
		l, err := session.AcquireExistingLock(p.SessionID)
		if errors.Is(err, session.ErrNotFound) || session.ValidateID(p.SessionID) != nil {
			s.writeUnknownSession(msg.ID, p.SessionID)
			return
		}
		if err != nil {
			s.writeError(msg.ID, errCodeInvalidParams, err.Error())
			return
		}
		lock = l
		defer func() { lock.Release() }()
	}

	// 1. Load persisted session
	persisted, err := session.Load(p.SessionID)
	if errors.Is(err, session.ErrNotFound) || session.ValidateID(p.SessionID) != nil {
		s.writeUnknownSession(msg.ID, p.SessionID)
		return
	}
	if err != nil {
		s.writeError(msg.ID, errCodeInternal, fmt.Sprintf("session %q can't be read: %v", p.SessionID, err))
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
	sess.RestoreSpend(persisted.Spend)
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
	if persisted.ModelChosen {
		s.restoreModel(as, persisted.Provider, persisted.Model)
	}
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
	s.replyLoaded(msg.ID, p.SessionID, as)
	s.reportLimits(p.SessionID, cwd, problems)
}

func (s *Server) replyLoaded(id json.RawMessage, sessionID string, as *acpSession) {
	s.reply(id, map[string]any{
		"sessionId": sessionID, "model": as.sess.Model(),
		"modes":         sessionModes(as.sess),
		"configOptions": s.configOptions(as),
		"messageCount":  as.sess.MessageCount(), "status": "ready",
	})
	if as.sess.MessageCount() > 0 {
		s.usageChanged(sessionID, as.sess, as.sess.ContextUsedTokens())
	}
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
			s.writeUnknownSession(msg.ID, p.SessionID)
		} else {
			s.writeError(msg.ID, errCodeInvalidParams, "session has an active prompt")
		}
		return nil
	}
	turnCtx, cancel := context.WithCancel(ctx)
	as.cancel, as.prompt = cancel, msg.ID
	as.turnDone = turnCtx.Done()
	as.work.Add(1)
	s.mu.Unlock()
	return func() {
		defer as.work.Done()
		defer cancel()
		code, message, reason := s.runPrompt(turnCtx, as, p)
		s.endTurn(p.SessionID, as)
		if code != 0 {
			s.writeError(msg.ID, code, message)
			return
		}
		s.reply(msg.ID, map[string]any{"stopReason": reason})
		if reason == "end_turn" {
			s.titleSession(ctx, p.SessionID, as)
		}
	}
}

// endTurn makes the session ready for the next prompt, with the model chosen
// while it was busy.
func (s *Server) endTurn(sessionID string, as *acpSession) {
	s.mu.Lock()
	for as.nextModel != nil {
		next := *as.nextModel
		as.nextModel = nil
		s.mu.Unlock()
		if err := s.useModel(as, next); err != nil {
			slog.Warn("acp: switch model after the turn", "session", sessionID, "error", err)
			s.optionsChanged(sessionID, as)
		}
		s.mu.Lock()
	}
	as.cancel, as.prompt = nil, nil
	as.turnDone = nil
	s.mu.Unlock()
}

// titleSession names a session after its first answer. It runs after the
// reply: nobody should wait for a title.
func (s *Server) titleSession(ctx context.Context, sessionID string, as *acpSession) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if as.leaving || as.stopTitle != nil || !as.untitled() {
		s.mu.Unlock()
		return
	}
	as.stopTitle = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		as.stopTitle = nil
		s.mu.Unlock()
	}()
	go func() {
		select {
		case <-s.disconnected:
			cancel()
		case <-ctx.Done():
		}
	}()
	title, err := as.sess.GenerateTitle(ctx)
	if err != nil || ctx.Err() != nil || !as.setTitle(title, false) {
		return
	}
	if err := as.persist(); err != nil {
		slog.Warn("acp: save session title", "session", sessionID, "error", err)
	}
	s.titleChanged(sessionID, title)
}

func (s *Server) runPrompt(turnCtx context.Context, as *acpSession, p promptParams) (int, string, string) {
	as.mu.Lock()
	modelErr := as.modelErr
	as.mu.Unlock()
	if modelErr != nil {
		return errCodeInternal, modelErr.Error(), ""
	}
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
	if as.untitled() {
		// Tells the session apart while it works; titleSession may do better.
		s.titleChanged(p.SessionID, as.sess.JournalTitle())
	}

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
			s.showCall(p.SessionID, as, ev.ToolID, ev.ToolName, ev.Content, "in_progress", ev.ToolInput)
		case "tool_result":
			s.finishCall(p.SessionID, as, ev)
		case "usage":
			if ev.Usage != nil {
				s.usageChanged(p.SessionID, as.sess, ev.Usage.PromptTokens+ev.Usage.CompletionTokens)
			}
		case "error":
			failure = ev.Content
		case "done":
			reason = ev.StopReason
		}
	}
	s.stopCalls(p.SessionID, as)
	// Cancelling makes the provider call fail, but the client asked for it.
	if turnCtx.Err() != nil {
		reason, failure = engine.StopCancelled, ""
	}
	stopReason := acpStopReason(reason)

	if err := as.persist(); err != nil {
		return errCodeInternal, "save session: " + err.Error(), ""
	}
	if failure != "" {
		if hint := reflecterr.ClassifyError(errors.New(failure)).Hint; hint != "" {
			failure += "\n" + hint
		}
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

// handleCancelRequest cancels the turn of a withdrawn prompt. Every other
// request is answered soon anyway.
func (s *Server) handleCancelRequest(msg rpcMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(msg.Params, &p); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, as := range s.sessions {
		if as.cancel != nil && bytes.Equal(as.prompt, p.RequestID) {
			as.cancel()
		}
	}
}

// toolCallKind maps a reflect tool name to the ACP ToolCall kind enum.
func toolCallKind(toolName string) string {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read", "smartread", "ls", "outline":
		return "read"
	case "glob", "grep", "codesearch", "fuzzyfind", "codematch", "codegraph", "impact", "searchx", "githistory":
		return "search"
	case "write", "edit", "multiedit", "structurededit", "patch", "notebookedit", "atomicmultiedit", "organizeimports", "autoimport", "strreplaceeditor":
		return "edit"
	case "delete":
		return "delete"
	case "bash", "powershell", "monitor", "runcode", "agent", "taskrun", "terminalcreate", "terminalsend", "terminalkill", "autoverify":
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
// tool call via session/request_permission. The request stays open until the
// client answers, the turn ends or the client disconnects: people leave agents
// working and come back later.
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
func (s *Server) permissionFnFor(sessionID string, as *acpSession) func(safety.PermissionRequest) {
	return func(req safety.PermissionRequest) {
		call := s.permissionCall(sessionID, as, req)
		allowed, always := s.requestPermissionOutcome(req.Context, permissionRequestParams(sessionID, req, call))
		if always {
			// Best-effort only: a failed remember degrades to allow-once
			// for this call (the bool below still honors the selection).
			as.sess.PermSvc().RememberSessionExact(req.ToolName, req.Identity, allowed)
		}
		if callID, _ := call["toolCallId"].(string); allowed && req.ToolID != "" {
			s.callStatus(sessionID, callID, "in_progress")
		}
		if req.Response != nil {
			req.Response <- allowed
		}
	}
}

// permissionRequestParams builds the ACP v1 session/request_permission
// params for one engine PermissionRequest about call.
func permissionRequestParams(sessionID string, req safety.PermissionRequest, call map[string]any) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"toolName":  req.ToolName,
		"identity":  req.Identity,
		"toolCall":  call,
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
	resp, ok := s.callContext(ctx, "session/request_permission", params, 0)
	if !ok {
		return false, false
	}
	return permissionOutcome(resp)
}

// callContext sends a server-initiated JSON-RPC request and waits for the
// response, without a time limit if timeout is zero.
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

	var expired <-chan time.Time
	if timeout > 0 {
		expired = time.After(timeout)
	}
	select {
	case resp := <-ch:
		return resp, ctx.Err() == nil
	case <-s.disconnected:
		return rpcMessage{}, false
	case <-ctx.Done():
	case <-turnDone:
	case <-expired:
	}
	// The client can stop asking the user; an answer would come too late.
	s.writeMessage(rpcMessage{JSONRPC: "2.0", Method: "$/cancel_request", Params: mustRaw(map[string]any{"requestId": id})})
	return rpcMessage{}, false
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

// writeUnknownSession is ACP's answer for a session that doesn't exist or
// isn't open here.
func (s *Server) writeUnknownSession(id json.RawMessage, sessionID string) {
	s.writeMessage(rpcMessage{JSONRPC: "2.0", ID: id, Error: &rpcError{
		Code: errCodeResourceNotFound, Message: "unknown sessionId", Data: map[string]any{"sessionId": sessionID},
	}})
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
