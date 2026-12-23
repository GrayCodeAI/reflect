package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	reflectmod "github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/terminal"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
	"github.com/GrayCodeAI/reflect/internal/harness/document"
	"github.com/GrayCodeAI/reflect/internal/lsp"
	"github.com/GrayCodeAI/reflect/internal/netutil"
	"github.com/GrayCodeAI/reflect/internal/observability/metrics"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	reflectsession "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

const maxRequestBodyBytes = 1 << 20

// sseWriteTimeout is the per-frame write deadline applied to SSE responses,
// and the time allowed to write the single answer of a buffered JSON run.
// It is far shorter than the server's absolute WriteTimeout so a client that
// stops reading releases the handler (and its concurrency slot) quickly,
// while still being generous enough for slow-but-alive clients of agentic
// streams. See writeSSE.
const sseWriteTimeout = 90 * time.Second

// Defaults for the daemon's global request throttling (H9). The chat limit is
// deliberately stricter than the general API limit because each generation is
// long-running and expensive. Both are per-IP token buckets.
const (
	defaultMaxConcurrentChat = 4
	defaultChatRatePerMin    = 30.0 // tokens per minute for /v1/chat
	defaultChatBurst         = 6
	defaultAPIRatePerMin     = 10.0 // tokens per minute for other authed routes
	defaultAPIBurst          = 4
)

// SessionFactory creates a configured engine session for a given request.
// The caller (cmd package) provides this, wiring system prompts, tools, keys.
type SessionFactory func(req ChatRequest) (*engine.Session, error)

// InvalidChatRequestError lets a SessionFactory reject a request without
// exposing internal construction errors as part of the public API. Factories
// should use it for user-controlled values such as an unknown agent persona.
type InvalidChatRequestError struct {
	Message string
	Err     error
}

func (e *InvalidChatRequestError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

func (e *InvalidChatRequestError) Unwrap() error { return e.Err }

// version is set via SetVersion from main.go at startup.
var version = reflectmod.Version

// SetVersion propagates the canonical reflect version into the daemon.
func SetVersion(v string) { version = v }

// Server is the reflect daemon HTTP server for programmatic/CI access.
type Server struct {
	addr      string
	relay     *http.ServeMux
	server    *http.Server
	startedAt time.Time
	sessions  sync.Map // sessionID -> *Session
	// A fixed stripe set serializes continuation and deletion for the same
	// durable ID without allowing arbitrary client-supplied IDs to grow a lock
	// map for the lifetime of the daemon.
	sessionLocks          [64]sync.Mutex
	newSession            SessionFactory
	apiKey                string
	browser               bool
	browserCancel         context.CancelFunc
	browserPrompts        sync.Map // unguessable request ID -> *pendingBrowserPrompt
	browserPlugins        func() (BrowserInventory, error)
	browserImages         attachment.Store
	browserSchedules      func() BrowserScheduleControls
	browserDocument       func() document.Provider
	browserTerminalAccess func() bool
	browserTerminals      *terminal.Store
	browserJournals       sync.Map // session ID -> liveActivityJournal, only for the duration of a browser turn
	gateways              *gatewayManager
	dsh                   *dshDaemonState

	// readyFn reports whether Relay's preflight/readiness dependencies are
	// initialized and the server can serve real traffic. It is consulted by
	// GET /v1/ready. A nil probe fails closed: a session factory alone does not
	// prove that Relay's catalog, credentials, and model selection are ready.
	readyMu sync.RWMutex
	readyFn func() (bool, string)

	// graphFactory projects a persisted Reflect session into the portable,
	// privacy-safe execution graph. The composition root supplies the builder;
	// the daemon owns only HTTP validation, authentication, and encoding.
	graphMu      sync.RWMutex
	graphFactory GraphFactory

	// graphLedger retains accepted POST /v1/graph/sync payloads for
	// idempotency and durable retention. Defaults to an in-memory ledger;
	// the composition root injects a SQLite-backed ledger for persistence
	// across daemon restarts.
	graphLedger GraphLedger

	// routePatterns records every "METHOD /path" pattern registered on the
	// relay so tests can verify the HTTP surface matches api/openapi.yaml.
	routePatterns []string

	// concurrencySem bounds the number of in-flight /v1/chat generations
	// server-wide. Per-session stripe locks already serialize the *same*
	// session; this caps total load across sessions (H9).
	concurrencySem chan struct{}
	// metrics registry tracks daemon-level request and resource metrics.
	metrics *metrics.Registry
	// cancelMu guards cancels, the sessionID -> cancel mapping used by
	// POST /v1/cancel to abort an in-flight generation (H10).
	cancelMu sync.Mutex
	cancels  map[string]*cancelEntry
	// steerMu guards steerers, the sessionID -> steering-queue mapping used
	// by POST /v1/sessions/{id}/steer to splice guidance into an in-flight
	// generation. Like cancels, entries live for the duration of the
	// generation only.
	steerMu  sync.Mutex
	steerers map[string]*streaming.SteeringQueue
	// liveMu guards liveSessions, the sessionID -> live engine-session
	// mapping used by the follow_up/enqueue delivery modes (steer endpoint
	// with mode=follow_up|enqueue, and POST /v1/sessions/{id}/follow-up) to
	// queue prompts on the in-flight generation's Session via
	// FollowUp/EnqueuePrompt. Same lifetime as steerers: registered in
	// handleChat, unregistered when the (possibly extended) generation's
	// event stream closes.
	liveMu       sync.Mutex
	liveSessions map[string]*engine.Session
	// reviewWG tracks in-flight `reflect review run` subprocesses spawned by
	// POST /v1/review so Stop can wait for them.
	reviewWG sync.WaitGroup
	// General per-IP token bucket for non-chat API routes.
	apiLimiter *ipLimiter
	// Per-IP token bucket for /v1/chat generations (heavier, so lower rate).
	chatLimiter *ipLimiter
	// corsOrigins is the list of allowed CORS origins. Empty disables CORS.
	corsOrigins []string
	// securityLog is the tamper-evident audit log for security events.
	securityLog *securitylog.Log
	// tlsCertFile and tlsKeyFile enable HTTPS when both are set.
	tlsCertFile string
	tlsKeyFile  string
	// maxAutonomy caps the autonomy tier clients may request (server-side
	// policy; zero means DefaultMaxAutonomy). The daemon has no human to
	// approve permission prompts, so full/YOLO must be operator-opted-in.
	maxAutonomy safety.AutonomyLevel
}

// ReadyResponse is the JSON response from GET /v1/ready.
type ReadyResponse struct {
	// Ready is true only when every dependency is initialized.
	Ready bool `json:"ready"`
	// Reason describes why the daemon is not ready (empty when ready).
	Reason string `json:"reason,omitempty"`
	// Uptime is the time since the server started.
	Uptime string `json:"uptime"`
}

// Config holds daemon configuration.
type Config struct {
	Port    int    `json:"port"`
	Host    string `json:"host"`
	LogFile string `json:"log_file"`
	APIKey  string `json:"api_key,omitempty"`
	// BrowserPairingCode enables an independent, loopback-only browser server.
	// The code can be exchanged once for the API key by the launched browser.
	BrowserPairingCode    string                           `json:"-"`
	BrowserPlugins        func() (BrowserInventory, error) `json:"-"`
	BrowserImages         attachment.Store                 `json:"-"`
	BrowserSchedules      func() BrowserScheduleControls   `json:"-"`
	BrowserDocument       func() document.Provider         `json:"-"`
	BrowserTerminalAccess func() bool                      `json:"-"`
	// Gateways configures optional messaging bridges (Telegram/Discord/Slack).
	// All are disabled by default; the daemon starts normally when none are set.
	Gateways GatewaysConfig `json:"gateways,omitempty"`
	// CORSOrigins configures allowed CORS origins for the daemon API.
	// Empty (default) disables CORS. Use ["*"] to allow all origins (dev only).
	CORSOrigins []string `json:"cors_origins,omitempty"`
	// TLSCertFile and TLSKeyFile enable HTTPS for the daemon. When both
	// are set, the server listens with TLS. Empty (default) uses plain HTTP.
	TLSCertFile string `json:"tls_cert_file,omitempty"`
	TLSKeyFile  string `json:"tls_key_file,omitempty"`
	// SecurityLog provides the audit log instance for tool execution
	// auditing. If nil, the server creates one from DefaultDir().
	SecurityLog *securitylog.Log `json:"-"`
	// MaxAutonomy caps both inherited settings and explicit chat requests.
	// A zero-value Config defaults to AutonomySemi.
	MaxAutonomy safety.AutonomyLevel `json:"-"`
	// MaxAutonomySet distinguishes an explicit supervised cap (zero) from the default.
	MaxAutonomySet bool `json:"-"`
	// GraphLedger durably retains accepted POST /v1/graph/sync payloads for
	// idempotency across daemon restarts. If nil, the server uses an
	// in-memory ledger (survives only the process lifetime).
	GraphLedger GraphLedger `json:"-"`
}

// DefaultMaxAutonomy is the highest autonomy tier a daemon client may
// request when the operator has not configured a higher cap. It is the
// single default mode (Semi-auto): safe reads/writes auto-approve but
// risky shell commands still gate behind permission, which is the most
// permissive setting that remains safe without a human in the loop.
const DefaultMaxAutonomy = safety.DefaultAutonomyLevel

// DefaultConfig returns reasonable defaults.
func DefaultConfig() Config {
	return Config{
		Port: 4590,
		Host: netutil.LoopbackHost,
	}
}

// ChatRequest is the JSON body for POST /v1/chat.
type ChatRequest struct {
	Prompt    string      `json:"prompt"`
	SessionID string      `json:"session_id,omitempty"`
	Model     string      `json:"model,omitempty"`
	MaxTurns  int         `json:"max_turns,omitempty"`
	Autonomy  string      `json:"autonomy,omitempty"`
	CWD       string      `json:"cwd,omitempty"`
	Agent     string      `json:"agent,omitempty"`
	Images    []ChatImage `json:"images,omitempty"`
}

// ChatResponse is the JSON response from POST /v1/chat.
type ChatResponse struct {
	SessionID  string `json:"session_id"`
	Response   string `json:"response"`
	TokensIn   int    `json:"tokens_in"`
	TokensOut  int    `json:"tokens_out"`
	TurnsTaken int    `json:"turns_taken"`
	Duration   string `json:"duration"`
	// DroppedQueuedPrompts and Notice surface the queued-prompt
	// cap-drop notice (see streamWithQueuedTurns) in response
	// metadata. Both are omitted when nothing was dropped, so an
	// under-cap response is unchanged.
	DroppedQueuedPrompts int    `json:"dropped_queued_prompts,omitempty"`
	Notice               string `json:"notice,omitempty"`
	// StopReason is set when the request was left unfinished, for example
	// "turn_limit" (engine.StopReason).
	StopReason string `json:"stop_reason,omitempty"`
}

// Session tracks an active daemon session.
type Session struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used"`
	Turns     int       `json:"turns"`
	CWD       string    `json:"cwd"`
	Agent     string    `json:"agent,omitempty"`
}

// HealthResponse is the JSON response from GET /v1/health.
type HealthResponse struct {
	Status    string `json:"status"`
	Version   string `json:"version"`
	Uptime    string `json:"uptime"`
	Sessions  int    `json:"active_sessions"`
	StartedAt string `json:"started_at"`
}

// New creates a new daemon server. If factory is nil, chat endpoint returns an error.
func New(cfg Config, factory SessionFactory) *Server {
	if cfg.Port < 0 {
		cfg.Port = DefaultConfig().Port
	}
	if cfg.Host == "" {
		cfg.Host = DefaultConfig().Host
	}

	s := &Server{
		addr:             fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		relay:            http.NewServeMux(),
		startedAt:        time.Now(),
		newSession:       factory,
		apiKey:           cfg.APIKey,
		browser:          cfg.BrowserPairingCode != "",
		browserPlugins:   cfg.BrowserPlugins,
		browserImages:    cfg.BrowserImages,
		browserSchedules: cfg.BrowserSchedules,
		concurrencySem:   make(chan struct{}, maxConcurrentFromEnv()),
		cancels:          make(map[string]*cancelEntry),
		steerers:         make(map[string]*streaming.SteeringQueue),
		liveSessions:     make(map[string]*engine.Session),
		apiLimiter:       newIPLimiter(defaultAPIRatePerMin/60, defaultAPIBurst),
		chatLimiter:      newIPLimiter(defaultChatRatePerMin/60, defaultChatBurst),
		metrics:          metrics.NewRegistry(),
		graphLedger:      cfg.GraphLedger,
	}
	if s.graphLedger == nil {
		s.graphLedger = newMemoryGraphLedger()
	}
	s.routes()
	if s.browser {
		s.browserDocument = cfg.BrowserDocument
		if s.browserDocument == nil {
			s.browserDocument = func() document.Provider { return LocalDocumentPreview }
		}
		s.browserTerminalAccess = cfg.BrowserTerminalAccess
		s.browserRoutes(cfg.BrowserPairingCode)
	}
	// Build the messaging-bridge manager. The daemon URL is finalised in Start
	// (port 0 resolves to a real port there); we pass the configured addr now so
	// Slack can register its webhook route on the relay, and patch the forward URL
	// for poll-based gateways at Start time.
	s.gateways = newGatewayManager(cfg.Gateways, "http://"+s.addr, cfg.APIKey, s)
	s.corsOrigins = cfg.CORSOrigins
	s.tlsCertFile = cfg.TLSCertFile
	s.tlsKeyFile = cfg.TLSKeyFile
	s.maxAutonomy = cfg.MaxAutonomy
	if !cfg.MaxAutonomySet && cfg.MaxAutonomy == 0 {
		s.maxAutonomy = DefaultMaxAutonomy
	}

	// Initialize the tamper-evident security event log. If a log is provided
	// in the config, use it; otherwise create one from the default directory.
	if cfg.SecurityLog != nil {
		s.securityLog = cfg.SecurityLog
	} else if secLog, err := securitylog.New(securitylog.DefaultDir()); err != nil {
		slog.Warn("failed to initialize security audit log", "error", err)
	} else {
		s.securityLog = secLog
	}

	s.server = &http.Server{
		Addr:              s.addr,
		Handler:           s.relay,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      300 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	if s.browser {
		ctx, cancel := context.WithCancel(context.Background())
		s.browserCancel = cancel
		s.browserTerminals = terminal.NewHostStore(ctx)
		s.server.BaseContext = func(net.Listener) context.Context { return ctx }
	}
	// Install middleware stack: request IDs → security headers → CORS → logging.
	s.installMiddleware()
	return s
}

// Start begins serving in the background. Returns the listening address.
func (s *Server) Start() (string, error) {
	if err := s.validateAuthConfig(); err != nil {
		return "", err
	}
	s.warnInsecureAuthConfig()

	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", s.addr)
	if err != nil {
		return "", fmt.Errorf("daemon listen: %w", err)
	}
	actualAddr := ln.Addr().String()
	s.addr = actualAddr

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("daemon server goroutine panicked", "recover", r)
			}
		}()
		var serveErr error
		if s.tlsCertFile != "" && s.tlsKeyFile != "" {
			serveErr = s.server.ServeTLS(ln, s.tlsCertFile, s.tlsKeyFile)
		} else {
			serveErr = s.server.Serve(ln)
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			slog.Error("daemon server error", "error", serveErr)
		}
	}()

	if !s.browser {
		if err := s.writePIDFile(); err != nil {
			slog.Warn("failed to write PID file", "error", err)
		}
	}

	// Point poll-based gateways at the now-resolved daemon URL and launch them.
	if s.gateways != nil {
		s.gateways.setDaemonURL("http://" + actualAddr)
		s.gateways.Start(context.Background())
	}

	slog.Info("reflect daemon started", "addr", actualAddr)
	return actualAddr, nil
}

// validateAuthConfig refuses to start the daemon with no API key on a
// non-loopback bind. The auth middleware (see auth) silently allows every
// request when apiKey == "", so a misconfigured production daemon would
// be wide open. The only safe no-key mode is loopback bind.
func (s *Server) validateAuthConfig() error {
	if s.browser {
		host, _, err := net.SplitHostPort(s.addr)
		if err != nil || !isLoopbackHost(host) || s.apiKey == "" {
			return fmt.Errorf("browser chat requires a loopback address and an API key")
		}
	}
	if s.apiKey == "" {
		host, _, err := net.SplitHostPort(s.addr)
		if err != nil {
			return fmt.Errorf("daemon: invalid bind address %q: %w", s.addr, err)
		}
		if !isLoopbackHost(host) {
			return fmt.Errorf("daemon: apiKey is empty and bind address %q is not loopback; refusing to start. Set Config.APIKey or bind to %s", s.addr, netutil.LoopbackHost)
		}
	}
	// A non-loopback bind exposes the API key and full conversation
	// history on the wire. Refuse to serve plaintext in that case:
	// remote callers must use TLS.
	host, _, err := net.SplitHostPort(s.addr)
	if err != nil {
		return fmt.Errorf("daemon: invalid bind address %q: %w", s.addr, err)
	}
	if !isLoopbackHost(host) && (s.tlsCertFile == "" || s.tlsKeyFile == "") {
		return fmt.Errorf("daemon: bind address %q is not loopback but TLS is not configured; refusing to start. Configure TLSCertFile/TLSKeyFile or bind to %s", s.addr, netutil.LoopbackHost)
	}
	return nil
}

// warnInsecureAuthConfig logs a WARN line when the daemon is started
// without an API key, even on a loopback bind. The user may not have
// intended to run an unauthenticated daemon.
func (s *Server) warnInsecureAuthConfig() {
	if s.apiKey != "" {
		return
	}
	slog.Warn(
		"reflect daemon started without API key authentication; only loopback access allowed",
		"addr", s.addr,
		"hint", "Set Config.APIKey to enable authentication, or keep the default loopback bind.",
	)
}

// isLoopbackHost reports whether host is a loopback address: an IP in
// 127.0.0.0/8 or ::1, the literal "localhost", or an empty string
// (which SplitHostPort returns when the address has no host part —
// treated as non-loopback to fail safe).
func isLoopbackHost(host string) bool {
	if host == "" || host == "localhost" {
		return host == "localhost" // "" is unsafe; "localhost" is loopback
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// SecurityLog returns the daemon's security audit log, or nil if unset.
func (s *Server) SecurityLog() *securitylog.Log {
	return s.securityLog
}

func (s *Server) Stop(ctx context.Context) error {
	if s.browserTerminals != nil {
		s.browserTerminals.Close()
	}
	if s.browserCancel != nil {
		s.browserCancel()
	}
	if s.gateways != nil {
		s.gateways.Stop()
	}
	if s.securityLog != nil {
		defer func() { _ = s.securityLog.Close() }()
	}
	// Wait for in-flight review subprocesses, bounded by the caller's context.
	reviewsDone := make(chan struct{})
	go func() {
		s.reviewWG.Wait()
		close(reviewsDone)
	}()
	select {
	case <-reviewsDone:
	case <-ctx.Done():
	}
	if !s.browser {
		_ = s.removePIDFile()
	}
	shutdownErr := s.server.Shutdown(ctx)
	// Process-wide MCP connections and LSP managers (improve8-A sharing)
	// have no per-session owner; the daemon owns their shutdown. Close
	// them after Shutdown has drained in-flight requests (a live tool
	// call must not be cut mid-flight) and even when Shutdown failed —
	// this daemon is stopping either way. Errors are logged, not
	// returned: Shutdown's result stays the stop outcome.
	if err := tool.CloseAllMCPServers(); err != nil {
		slog.Error("close shared MCP servers failed", "err", err)
	}
	if err := lsp.CloseSharedManagers(); err != nil {
		slog.Error("close shared LSP managers failed", "err", err)
	}
	return shutdownErr
}

// ServeHTTP dispatches a request through the complete configured middleware
// and authentication chain. Hosts may embed the same routes without listening.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.server.Handler.ServeHTTP(w, r) }

// Addr returns the listening address.
func (s *Server) Addr() string {
	return s.addr
}

// SetReadyFn installs a custom readiness probe. The probe should return
// (true, "") when all dependencies (session store, provider connectivity) are
// initialized, or (false, reason) otherwise. Passing nil restores the default
// probe. This is additive and safe to call concurrently with serving.
func (s *Server) SetReadyFn(fn func() (bool, string)) {
	s.readyMu.Lock()
	s.readyFn = fn
	s.readyMu.Unlock()
}

// SetGraphFactory installs the read-only execution-graph projection used by
// GET /v1/sessions/{id}/graph. Passing nil makes the endpoint unavailable.
func (s *Server) SetGraphFactory(factory GraphFactory) {
	s.graphMu.Lock()
	s.graphFactory = factory
	s.graphMu.Unlock()
}

// ready evaluates readiness using the installed Relay probe. It fails closed
// when the engine is absent or the composition root did not install a probe;
// merely having a factory does not prove provider readiness.
func (s *Server) ready() (bool, string) {
	s.readyMu.RLock()
	fn := s.readyFn
	s.readyMu.RUnlock()
	if fn != nil {
		return fn()
	}
	if s.newSession == nil {
		return false, "engine not configured"
	}
	return false, "Relay readiness probe not configured"
}

func (s *Server) routes() {
	s.handle("GET /v1/health", s.handleHealth)
	s.handle("GET /v1/status", s.auth(s.rate(s.handleStatus, s.apiLimiter)))
	s.handle("GET /v1/agent/status", s.auth(s.rate(s.handleAgentStatus, s.apiLimiter)))
	s.handle("GET /v1/ready", s.handleReady)
	s.handle("POST /v1/chat", s.auth(s.rate(s.handleChat, s.chatLimiter)))
	s.handle("POST /v1/cancel", s.auth(s.rate(s.handleCancel, s.apiLimiter)))
	s.handle("POST /v1/sessions/{id}/steer", s.auth(s.rate(s.handleSteer, s.apiLimiter)))
	s.handle("POST /v1/sessions/{id}/follow-up", s.auth(s.rate(s.handleFollowUp, s.apiLimiter)))
	s.handle("GET /v1/sessions", s.auth(s.rate(s.handleListSessions, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}", s.auth(s.rate(s.handleGetSession, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/children", s.auth(s.rate(s.handleGetSessionChildren, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/children/{childId}/diff", s.auth(s.rate(s.handleGetChildDiff, s.apiLimiter)))
	s.handle("POST /v1/sessions/{id}/children/{childId}/merge", s.auth(s.rate(s.handleMergeChild, s.apiLimiter)))
	s.handle("DELETE /v1/sessions/{id}/children/{childId}", s.auth(s.rate(s.handleDropChild, s.apiLimiter)))
	s.handle("GET /v1/specs/mockups", s.auth(s.rate(s.handleGetSpecMockups, s.apiLimiter)))
	s.handle("POST /v1/specs/mockups/preview", s.auth(s.rate(s.handleStartSpecMockupPreview, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/messages", s.auth(s.rate(s.handleGetMessages, s.apiLimiter)))
	s.handle("POST /v1/sessions/{id}/lease", s.auth(s.rate(s.handleAcquireLease, s.apiLimiter)))
	s.handle("DELETE /v1/sessions/{id}/lease", s.auth(s.rate(s.handleReleaseLease, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/graph", s.auth(s.rate(s.handleGetSessionGraph, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/outline", s.auth(s.rate(s.handleGetSessionOutline, s.apiLimiter)))
	s.handle("GET /v1/sessions/{id}/export", s.auth(s.rate(s.handleExportSession, s.apiLimiter)))
	s.handle("POST /v1/sessions/{id}/voice", s.auth(s.rate(s.handleSessionVoice, s.apiLimiter)))
	s.handle("POST /v1/webhooks/trigger", s.rate(s.handleWebhookTrigger, s.apiLimiter))
	s.handle("GET /v1/superagent/attention", s.auth(s.rate(s.handleSuperagentAttention, s.apiLimiter)))
	s.handle("POST /v1/superagent/attention/{id}/resolve", s.auth(s.rate(s.handleResolveSuperagentAttention, s.apiLimiter)))
	s.handle("POST /v1/graph/sync", s.auth(s.rate(s.handleGraphSync, s.apiLimiter)))
	s.handle("GET /v1/projects/{projectId}/graph", s.auth(s.rate(s.handleGraphRead, s.apiLimiter)))
	s.handle("DELETE /v1/sessions/{id}", s.auth(s.rate(s.handleDeleteSession, s.apiLimiter)))
	s.handle("GET /v1/stats", s.auth(s.rate(s.handleStats, s.apiLimiter)))
	s.handle("GET /v1/metrics", s.auth(s.rate(s.handleMetrics, s.apiLimiter)))
	s.RegisterReviewRoutes()
}

// handle registers a handler on the relay and records the pattern for
// spec-parity verification (see openapi_parity_test.go).
func (s *Server) handle(pattern string, h http.HandlerFunc) {
	s.routePatterns = append(s.routePatterns, pattern)
	s.relay.HandleFunc(pattern, h)
}

// rate wraps a handler with per-IP rate limiting (H9). Rejected requests get
// 429 with a Retry-After hint.
func (s *Server) rate(next http.HandlerFunc, lim *ipLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lim != nil && !lim.Allow(clientIP(r)) {
			s.metrics.Counter("http.rate_limited_total").Inc()
			w.Header().Set("Retry-After", "2")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
			return
		}
		next(w, r)
	}
}

// cancelEntry pairs a generation's cancel func with an identity pointer so
// unregisterCancel can remove only the *current* generation's entry (a later
// session may have replaced it).
type cancelEntry struct {
	cancel context.CancelFunc
}

// registerCancel records the cancel func for a session's in-flight
// generation so POST /v1/cancel can abort it.
func (s *Server) registerCancel(sessionID string, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	s.cancels[sessionID] = &cancelEntry{cancel: cancel}
	s.cancelMu.Unlock()
}

// unregisterCancel removes a session's cancel entry; it is a no-op if the
// entry no longer belongs to this cancel func.
func (s *Server) unregisterCancel(sessionID string, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	if e := s.cancels[sessionID]; e != nil && e.cancel != nil {
		// Funcs are only comparable to nil, so compare code pointers.
		if reflect.ValueOf(e.cancel).Pointer() == reflect.ValueOf(cancel).Pointer() {
			delete(s.cancels, sessionID)
		}
	}
	s.cancelMu.Unlock()
}

// cancelSession aborts the in-flight generation for sessionID, if any.
// Returns true when a generation was active and was cancelled.
func (s *Server) cancelSession(sessionID string) bool {
	s.cancelMu.Lock()
	e := s.cancels[sessionID]
	s.cancelMu.Unlock()
	if e == nil || e.cancel == nil {
		return false
	}
	e.cancel()
	return true
}

// registerSteerer records the steering queue of a session's in-flight
// generation so POST /v1/sessions/{id}/steer can splice guidance into it.
func (s *Server) registerSteerer(sessionID string, sq *streaming.SteeringQueue) {
	if sq == nil {
		return
	}
	s.steerMu.Lock()
	s.steerers[sessionID] = sq
	s.steerMu.Unlock()
}

// unregisterSteerer removes a session's steering entry; it is a no-op when the
// generation was replaced by a newer one holding a different queue.
func (s *Server) unregisterSteerer(sessionID string, sq *streaming.SteeringQueue) {
	s.steerMu.Lock()
	if s.steerers[sessionID] == sq {
		delete(s.steerers, sessionID)
	}
	s.steerMu.Unlock()
}

// isEphemeralHunkSessionID reports whether id has the ephemeral
// session-<unixnano> shape minted by hunkreview.NewTracker for a "" ID —
// the per-request tracker the daemon factory installs. Named session IDs
// are deliberately excluded: their shadow dirs may be reattachable.
func isEphemeralHunkSessionID(id string) bool {
	suffix, ok := strings.CutPrefix(id, "session-")
	if !ok || suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// registerLiveSession records the live engine session of an in-flight
// generation so the follow_up/enqueue modes can queue follow-up prompts on
// it (Session.FollowUp / Session.EnqueuePrompt) while it runs.
func (s *Server) registerLiveSession(sessionID string, sess *engine.Session) {
	if sess == nil {
		return
	}
	s.liveMu.Lock()
	if s.liveSessions == nil {
		s.liveSessions = make(map[string]*engine.Session)
	}
	s.liveSessions[sessionID] = sess
	s.liveMu.Unlock()
}

// unregisterLiveSession removes a session's live-session entry; it is a
// no-op when a newer generation replaced it. Called both by handleChat's
// defer and by streamWithQueuedTurns when the generation's event stream
// closes, so producers stop seeing the session as soon as no further
// queued turns can be drained.
func (s *Server) unregisterLiveSession(sessionID string, sess *engine.Session) {
	s.liveMu.Lock()
	if s.liveSessions[sessionID] == sess {
		delete(s.liveSessions, sessionID)
	}
	s.liveMu.Unlock()
}

// liveSession returns the live engine session for an in-flight generation,
// or nil when no generation is active for the session.
func (s *Server) liveSession(sessionID string) *engine.Session {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return s.liveSessions[sessionID]
}

// maxConcurrentFromEnv reads REFLECT_DAEMON_MAX_CONCURRENT (clamped to >= 1) so
// operators can tune the global chat concurrency cap without a rebuild.
func maxConcurrentFromEnv() int {
	n := defaultMaxConcurrentChat
	if raw := os.Getenv("REFLECT_DAEMON_MAX_CONCURRENT"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			n = parsed
		}
	}
	return n
}

// RoutePatterns returns a copy of every registered "METHOD /path" pattern.
func (s *Server) RoutePatterns() []string {
	out := make([]string, len(s.routePatterns))
	copy(out, s.routePatterns)
	return out
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		token = strings.TrimPrefix(token, "Bearer ")
		if token == "" {
			token = r.Header.Get("X-API-Key")
		}
		if s.apiKey == "" {
			// No API key configured — always allow, but still perform a constant-time
			// comparison against a dummy value to avoid leaking "no auth configured" via timing.
			_ = constantTimeEqual(token, "no-auth-configured-dummy")
			next(w, r)
			return
		}
		if !constantTimeEqual(token, s.apiKey) {
			// Audit: log failed authentication attempt.
			if s.securityLog != nil {
				reqID := RequestIDFromContext(r.Context())
				_, _ = s.securityLog.Append(
					securitylog.SeverityWarning,
					"auth_denied",
					fmt.Sprintf("auth failed: wrong token (ip=%s, path=%s, request_id=%s)", clientIP(r), r.URL.Path, reqID),
					"", reqID,
				)
			}
			s.metrics.Counter("auth_denied_total").Inc()
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func constantTimeEqual(a, b string) bool {
	// Length mismatch check short-circuits via early return, which
	// leaks the length difference via timing. This is an accepted
	// trade-off for bearer-token authentication — tokens are fixed
	// length and the comparison result is not secret.
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeJSONLimit(w, r, dst, maxRequestBodyBytes)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body must contain a single JSON object"})
		return false
	}
	return true
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	sessionCount := 0
	s.sessions.Range(func(_, _ any) bool {
		sessionCount++
		return true
	})

	resp := HealthResponse{
		Status:    "ok",
		Version:   version,
		Uptime:    time.Since(s.startedAt).Round(time.Second).String(),
		Sessions:  sessionCount,
		StartedAt: s.startedAt.Format(time.RFC3339),
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleReady is the readiness probe. Unlike /v1/health (liveness, always 200
// while the process is up), /v1/ready returns 200 only when all dependencies
// are initialized and 503 otherwise, so orchestrators can gate traffic.
func (s *Server) handleReady(w http.ResponseWriter, _ *http.Request) {
	ok, reason := s.ready()
	resp := ReadyResponse{
		Ready:  ok,
		Reason: reason,
		Uptime: time.Since(s.startedAt).Round(time.Second).String(),
	}
	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

func wantsSSE(r *http.Request) bool {
	return r.Header.Get("Accept") == "text/event-stream"
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	// Reserve capacity before reading image batches as well as running
	// inference, so parallel uploads share the daemon's memory bound.
	select {
	case s.concurrencySem <- struct{}{}:
		defer func() { <-s.concurrencySem }()
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "server busy: too many concurrent generations in flight"})
		return
	}
	var req ChatRequest
	if !s.decodeChat(w, r, &req) {
		return
	}
	if req.Prompt == "" && len(req.Images) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt is required"})
		return
	}

	if s.newSession == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "engine not configured"})
		return
	}

	start := time.Now()
	requestedID := strings.TrimSpace(req.SessionID)
	if requestedID != "" && !validSessionID(requestedID) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "invalid session id: must be 1-128 characters using letters, digits, dash, underscore, or dot (reserved: . and ..)",
			Code:  "invalid_session_id",
		})
		return
	}

	sessionID := requestedID
	if sessionID == "" {
		var idErr error
		sessionID, idErr = newSessionID()
		if idErr != nil {
			slog.Error("session id generation failed", "err", idErr)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "session creation failed"})
			return
		}
	}

	lock := s.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()

	var saved *reflectsession.Session
	var writer *reflectsession.LockFile
	var loadErr error
	if requestedID != "" {
		writer, loadErr = reflectsession.AcquireExistingLock(sessionID)
		if loadErr == nil {
			saved, loadErr = reflectsession.Load(sessionID)
		}
	} else {
		writer, loadErr = reflectsession.AcquireLock(sessionID)
	}
	defer writer.Release()
	if loadErr != nil {
		var busy *reflectsession.SessionLockedError
		switch {
		case errors.As(loadErr, &busy):
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "session is open in another frontend", Code: "session_locked"})
		case errors.Is(loadErr, reflectsession.ErrNotFound):
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "session not found", Code: "session_not_found"})
		default:
			slog.Error("open chat session failed", "err", loadErr, "session_id", sessionID)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "session load failed", Code: "session_load_failed"})
		}
		return
	}
	if saved != nil {
		if err := saved.CheckWorkspace(nil); err != nil {
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error(), Code: "session_workspace_mismatch"})
			return
		}
		if strings.TrimSpace(req.Model) == "" {
			req.Model = saved.Model
		}
		if strings.TrimSpace(req.Agent) == "" {
			req.Agent = saved.Agent
		}
	}

	requestedCWD := strings.TrimSpace(req.CWD)
	switch {
	case requestedCWD != "":
		canonicalCWD, cwdErr := canonicalSessionCWD(requestedCWD)
		if cwdErr != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{
				Error:   "invalid cwd",
				Code:    "invalid_cwd",
				Details: cwdErr.Error(),
			})
			return
		}
		req.CWD = canonicalCWD
	case saved != nil && saved.CWD != "":
		// CWD is durable session metadata. Inherit it on continuation even
		// if that directory has since been removed.
		req.CWD = saved.CWD
	default:
		canonicalCWD, cwdErr := canonicalSessionCWD("")
		if cwdErr != nil {
			slog.Error("resolve daemon cwd failed", "err", cwdErr)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "session creation failed"})
			return
		}
		req.CWD = canonicalCWD
	}

	req.SessionID = sessionID
	req.Agent = strings.TrimSpace(req.Agent)

	sess, err := s.newSession(req)
	if err != nil {
		var requestErr *InvalidChatRequestError
		if errors.As(err, &requestErr) {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{
				Error: requestErr.Message,
				Code:  "invalid_chat_request",
			})
			return
		}
		slog.Error("session create failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session creation failed"})
		return
	}
	if sess == nil {
		slog.Error("session factory returned nil session")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session creation failed"})
		return
	}
	// Request-scoped hunk shadow cleanup: the factory mints an ephemeral
	// session-<nano> tracker per request (EnableHunkTracking with no ID),
	// the session is discarded at handler return, and the next request
	// builds a fresh tracker — the shadow dir is dead at request end.
	// Registered first so LIFO runs it after genCancel and the live-session
	// unregistration; Tracker.Close is terminal (hooks become no-ops), so
	// a generation goroutine still unwinding after an SSE disconnect
	// cannot recreate the tree. Named-session trackers are never touched.
	if tr := sess.HunkTracker(); tr != nil && isEphemeralHunkSessionID(tr.SessionID()) {
		defer func() {
			if err := tr.Close(); err != nil {
				slog.Warn("hunk shadow cleanup failed", "session_id", sessionID, "error", err)
			}
		}()
	}
	sess.SetPersistID(sessionID)
	sess.KeepWAL(sessionID)
	if s.browserTerminals != nil {
		sess.Tools().SetTerminalStore(s.browserTerminals)
	}
	if saved != nil {
		sess.RestoreSpendUSD(saved.SpentUSD)
		sess.RestoreTokenCounts(saved.PromptTokens, saved.CompletionTokens, saved.CacheReadTokens, saved.CacheWriteTokens)
		if saved.WorkMode != "" {
			if err := sess.SetWorkMode(engine.WorkMode(saved.WorkMode)); err != nil {
				slog.Error("restore saved work mode failed", "err", err, "session_id", sessionID)
				writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "invalid saved work mode", Code: "session_load_failed"})
				return
			}
		}
		if err := sess.RestoreConversation(reflectsession.ToRuntimeMessages(saved.Messages), saved.Events); err != nil {
			slog.Error("replay session event journal failed", "err", err, "session_id", sessionID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session event journal replay failed"})
			return
		}
		// Mark the end of the seeded (resumed) event sequence. Events before
		// this marker came from the seed; events after are live (DSH
		// session-endseed seam).
		sess.Persistence().Journal().AppendSessionEndSeed()
	} else {
		saved = &reflectsession.Session{ID: sessionID, CreatedAt: start}
	}

	// Both interactive browser turns and noninteractive API turns observe the
	// server ceiling, including when the factory inherited personal settings.
	level := min(sess.PermSvc().RuntimeState().Autonomy, s.maxAutonomy)
	if req.Autonomy != "" {
		level = safety.ParseAutonomyLevel(req.Autonomy)
		if level > s.maxAutonomy {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{
				Error: fmt.Sprintf("autonomy %q exceeds the daemon's configured maximum (%s)", level.String(), s.maxAutonomy.String()),
				Code:  "autonomy_denied",
			})
			return
		}
	}
	sess.PermSvc().SetBoundedAutonomy(level)

	// The central PermissionEngine auto-allows calls permitted by the active
	// profile. If it reaches this callback, the daemon has no human UI to answer
	// the prompt, so fail closed rather than duplicating the legacy tier logic.
	sess.PermSvc().SetClassifierUnattended(true)
	sess.SetPermissionFn(func(pr safety.PermissionRequest) {
		if pr.Response != nil {
			pr.Response <- false
		}
	})

	if req.MaxTurns > 0 {
		if setErr := sess.SetMaxTurns(req.MaxTurns); setErr != nil {
			slog.Error("invalid max turns", "err", setErr, "max_turns", req.MaxTurns)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid max_turns"})
			return
		}
	}

	sess.ResumeTurnSchedules()
	if len(req.Images) == 0 {
		sess.AddUser(req.Prompt)
	} else if !s.admitChatImages(w, r, sess, req) {
		return
	}
	req.Images = nil

	// Derive a cancellable generation context so POST /v1/cancel can abort an
	// in-flight generation for this session (H10). The entry lives for the
	// duration of the generation only.
	genCtx, genCancel := context.WithCancel(r.Context())
	defer genCancel()
	var browserEvents <-chan browserEvent
	if s.browser && wantsSSE(r) && r.Header.Get("X-Reflect-Interactive") == "1" {
		turn := &browserTurn{ctx: genCtx, session: sessionID, events: make(chan browserEvent, 8), pending: &s.browserPrompts}
		turn.attach(sess)
		browserEvents = turn.events
	}
	if s.browser {
		// Reclaim a cancelled generation's PTYs while this request still
		// owns the session writer lock. A subsequent turn cannot race it.
		defer func() {
			if genCtx.Err() != nil {
				s.browserTerminals.CloseSession(sessionID)
			}
		}()
		if log := sess.Journal(); log != nil {
			s.browserJournals.Store(sessionID, liveActivityJournal{journal: log, after: log.LastSequence()})
			defer s.browserJournals.Delete(sessionID)
		}
	}
	s.registerCancel(sessionID, genCancel)
	defer s.unregisterCancel(sessionID, genCancel)
	// Expose the live generation's steering queue so POST
	// /v1/sessions/{id}/steer can splice guidance into this run. Same
	// lifetime as the cancel entry.
	steerSQ := sess.Persistence().Steering()
	s.registerSteerer(sessionID, steerSQ)
	defer s.unregisterSteerer(sessionID, steerSQ)
	// Expose the live session itself so POST .../steer with
	// mode=follow_up|enqueue (and POST .../follow-up) can queue prompts for
	// delivery after this run via Session.FollowUp/EnqueuePrompt. Same
	// lifetime as the steerer entry; streamWithQueuedTurns also unregisters
	// when the generation's event stream closes.
	s.registerLiveSession(sessionID, sess)
	defer s.unregisterLiveSession(sessionID, sess)

	if wantsSSE(r) {
		// Publish the user turn before exposing the session ID in streaming
		// response headers. Even if the client disconnects mid-stream, the ID
		// it received remains retrievable and resumable.
		if saveErr := persistDaemonSession(req, sess, saved); saveErr != nil {
			slog.Error("persist streaming session start failed", "err", saveErr, "session_id", sessionID)
			writeSessionSaveError(w, saveErr)
			return
		}
	}

	events, err := sess.Stream(genCtx)
	if err != nil {
		slog.Error("stream failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "stream failed"})
		return
	}
	// Run-end drain for queued follow-up/enqueue prompts: wrap the first
	// generation's event channel so that, when it closes without error or
	// cancellation, queued prompts are delivered as successive turns
	// (AddUser + Stream again) into the same response, until the queues are
	// empty or the per-request cap trips. Both completion paths (SSE and
	// buffered JSON) consume the merged channel unchanged.
	events = s.streamWithQueuedTurns(genCtx, sessionID, sess, events)
	if wantsSSE(r) {
		streamSSE(genCtx, s, w, r, events, browserEvents, sessionID, req, sess, saved, start)
		return
	}

	writeJSONResponse(genCtx, s, w, events, sessionID, req, sess, saved, start)
}

// maxQueuedTurnsPerRequest caps how many queued follow-up/enqueue prompts
// one /v1/chat request auto-delivers after its primary generation. The cap
// bounds how long a chat response can be extended by producers queueing
// prompts during the run; prompts still queued at the cap are dropped with
// the per-request session (logged, and notified to the chat client via
// one "notice" StreamEvent carrying only the dropped count) rather than
// extending the response indefinitely.
const maxQueuedTurnsPerRequest = 8

// streamWithQueuedTurns merges successive generations into one event
// channel: it forwards the first Stream's events, then — mirroring the
// TUI's run-end drain (cmd/chat_submit.go drainFollowUpsAtRunEnd) — drains
// the session's follow_up lane (Session.DrainFollowUps, authoritative
// PromptQueue copy) followed by the enqueue lane
// (PromptQueue.DrainMode(QueueEnqueue)), and delivers each queued prompt
// FIFO as its own turn (AddUser + Stream) whose events are forwarded into
// the same channel. It re-drains after each batch, so prompts queued while
// an auto-delivered turn runs are picked up too, until both lanes are
// empty. Delivery stops — without resurrecting the generation — when the
// context is cancelled, when any run emits an error event, when the
// per-request cap trips, or in legacy REFLECT_QUEUE_MODES=0 mode (typed
// lanes off; the producers reject queueing there, and the engine loop's
// legacy drain-all already handled steering copies mid-run). When the
// cap trips, one ctx-aware "notice" event (dropped count only, no
// prompt content) is emitted before returning, so the chat client
// learns its queued prompts were discarded instead of only seeing a
// server log line. The live session registration is dropped when the
// merged channel closes, so a producer racing the response tail gets
// the same 404 as steer parity.
func (s *Server) streamWithQueuedTurns(ctx context.Context, sessionID string, sess *engine.Session, first <-chan engine.StreamEvent) <-chan engine.StreamEvent {
	out := make(chan engine.StreamEvent, 64)
	go func() {
		defer close(out)
		defer s.unregisterLiveSession(sessionID, sess)

		// forward copies one generation's events into out. failed reports
		// an error event was seen; ok is false when ctx ended the forward.
		// Either way the generation has ended, so out closes after it.
		forward := func(events <-chan engine.StreamEvent) (failed, ok bool) {
			for ev := range events {
				if ev.Type == "error" {
					failed = true
				}
				select {
				case out <- ev:
				case <-ctx.Done():
					for range events {
					}
					return failed, false
				}
			}
			return failed, true
		}

		failed, ok := forward(first)
		if !ok || failed || ctx.Err() != nil || !engine.QueueModesEnabled() {
			return
		}
		delivered := 0
		for {
			batch := sess.DrainFollowUps()
			if pq := sess.PromptQueue(); pq != nil {
				for _, p := range pq.DrainMode(engine.QueueEnqueue) {
					batch = append(batch, p.Text)
				}
			}
			if len(batch) == 0 {
				return
			}
			for i, rawText := range batch {
				text := strings.TrimSpace(rawText)
				if text == "" {
					continue
				}
				if delivered >= maxQueuedTurnsPerRequest {
					// Count every prompt dropped at the cap: the
					// non-empty remainder of this drained batch,
					// plus anything queued in the lanes while the
					// delivered turns ran (drained here — those
					// prompts are dropped with the session either
					// way). Count only; never prompt content.
					dropped := countNonEmptyQueuedPrompts(batch[i:]) +
						drainRemainingQueuedPromptCount(sess)
					slog.Warn("queued-turn cap reached; remaining queued prompts dropped with session",
						"session_id", sessionID, "delivered", delivered, "dropped", dropped)
					if dropped > 0 {
						select {
						case out <- engine.StreamEvent{
							Type:                 "notice",
							Content:              fmt.Sprintf("queued-prompt cap reached: dropped %d queued prompt(s) (per-request cap %d)", dropped, maxQueuedTurnsPerRequest),
							DroppedQueuedPrompts: dropped,
						}:
						case <-ctx.Done():
						}
					}
					return
				}
				if ctx.Err() != nil {
					return
				}
				sess.AddUser(text)
				next, err := sess.Stream(ctx)
				delivered++
				if err != nil {
					slog.Error("queued follow-up stream failed", "err", err, "session_id", sessionID)
					select {
					case out <- engine.StreamEvent{Type: "error", Content: "queued follow-up stream failed: " + err.Error()}:
					case <-ctx.Done():
					}
					return
				}
				failed, ok := forward(next)
				if !ok || failed || ctx.Err() != nil {
					return
				}
			}
			// Batch delivered; loop to re-drain anything queued while the
			// auto-delivered turns were running.
		}
	}()
	return out
}

// countNonEmptyQueuedPrompts counts the prompts a drain would
// deliver: whitespace-only entries are skipped by the delivery loop,
// so they never count as dropped.
func countNonEmptyQueuedPrompts(texts []string) int {
	n := 0
	for _, text := range texts {
		if strings.TrimSpace(text) != "" {
			n++
		}
	}
	return n
}

// drainRemainingQueuedPromptCount drains both run-end lanes (the
// same authoritative follow-up + enqueue drains the delivery loop
// uses) and returns how many deliverable prompts they held. Used at
// the queued-turn cap so the drop notice counts prompts queued while
// the delivered turns ran, not just the current batch remainder.
func drainRemainingQueuedPromptCount(sess *engine.Session) int {
	if sess == nil {
		return 0
	}
	n := countNonEmptyQueuedPrompts(sess.DrainFollowUps())
	if pq := sess.PromptQueue(); pq != nil {
		for _, p := range pq.DrainMode(engine.QueueEnqueue) {
			if strings.TrimSpace(p.Text) != "" {
				n++
			}
		}
	}
	return n
}

// streamSSE writes a streaming response as SSE events, observing client
// disconnect via r.Context().Done() so the handler does not keep pushing
// events to a dead connection. What the turn did until then is saved. genCtx is the generation's own context: the
// engine ends a cancelled run without a "done" event, so only genCtx tells a
// run stopped by POST /v1/cancel from one that finished.
func streamSSE(genCtx context.Context, s *Server, w http.ResponseWriter, r *http.Request, events <-chan engine.StreamEvent, browserEvents <-chan browserEvent, sessionID string, req ChatRequest, sess *engine.Session, saved *reflectsession.Session, start time.Time) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Reflect-Session-ID", sessionID)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	flusher, _ := w.(http.Flusher)
	rc := http.NewResponseController(w)
	var totalIn, totalOut, turns int
	var streamErr, stopReason string
	var droppedQueued int
	var lastBrowserStatus string
	ended := false
	defer func() {
		if ended {
			return
		}
		s.cancelSession(sessionID)
		for range events {
		}
		if err := persistDaemonSession(req, sess, saved); err != nil {
			slog.Error("persist abandoned session failed", "err", err, "session_id", sessionID)
		}
	}()

	for {
		select {
		case update := <-browserEvents:
			payload, err := json.Marshal(update.payload)
			if err != nil || !writeSSE(w, rc, "event: %s\ndata: %s\n\n", update.name, payload) {
				s.abortStreamedSession(sessionID)
				return
			}
			flushSSE(flusher)
		case <-r.Context().Done():
			slog.Info("SSE client disconnected", "session_id", sessionID)
			return
		case ev, ok := <-events:
			if !ok {
				ended = true
				if saveErr := persistDaemonSession(req, sess, saved); saveErr != nil {
					slog.Error("persist streaming session failed", "err", saveErr, "session_id", sessionID)
					_, detail := sessionSaveError(saveErr)
					if writeSSE(w, rc, "event: error\ndata: %s\n\n", detail.Error) {
						flushSSE(flusher)
					}
					return
				}
				s.trackSession(sessionID, req, saved, start, turns)
				if genCtx.Err() != nil {
					stopReason, streamErr = string(engine.StopCancelled), ""
				}
				if streamErr != "" {
					slog.Error("chat generation failed", "err", streamErr, "session_id", sessionID)
					data := strings.ReplaceAll(strings.ReplaceAll(streamErr, "\r\n", "\n"), "\r", "\n")
					if writeSSE(w, rc, "event: error\ndata: %s\n\n", strings.ReplaceAll(data, "\n", "\ndata: ")) {
						flushSSE(flusher)
					}
					return
				}
				donePayload := map[string]interface{}{
					"session_id":  sessionID,
					"tokens_in":   totalIn,
					"tokens_out":  totalOut,
					"turns_taken": turns,
				}
				if droppedQueued > 0 {
					donePayload["dropped_queued_prompts"] = droppedQueued
				}
				if stopReason != "" {
					donePayload["stop_reason"] = stopReason
				}
				doneData, _ := json.Marshal(donePayload)
				if writeSSE(w, rc, "event: done\ndata: %s\n\n", doneData) {
					flushSSE(flusher)
				}
				return
			}
			if browserEvents != nil {
				if status, ok := browserStatus(ev); ok && status != lastBrowserStatus {
					payload, _ := json.Marshal(status)
					if !writeSSE(w, rc, "event: status\ndata: %s\n\n", payload) {
						s.abortStreamedSession(sessionID)
						return
					}
					lastBrowserStatus = status
				}
			}
			switch ev.Type {
			case "content":
				data := strings.ReplaceAll(strings.ReplaceAll(ev.Content, "\r\n", "\n"), "\r", "\n")
				for _, line := range strings.Split(data, "\n") {
					if !writeSSE(w, rc, "data: %s\n", line) {
						s.abortStreamedSession(sessionID)
						return
					}
				}
				if !writeSSE(w, rc, "\n") {
					s.abortStreamedSession(sessionID)
					return
				}
			case "usage":
				if ev.Usage != nil {
					totalIn += ev.Usage.PromptTokens
					totalOut += ev.Usage.CompletionTokens
					turns++
				}
			case "done":
				stopReason = unfinished(ev)
			case "notice":
				// Queued-prompt cap drop: the delivered turns
				// succeeded, so this is not an error — write one
				// framed notice event (single-line JSON data) and
				// let the terminal done frame follow as usual.
				droppedQueued += ev.DroppedQueuedPrompts
				payload, mErr := json.Marshal(map[string]any{
					"dropped_queued_prompts": ev.DroppedQueuedPrompts,
					"message":                ev.Content,
				})
				if mErr != nil || !writeSSE(w, rc, "event: notice\ndata: %s\n\n", payload) {
					s.abortStreamedSession(sessionID)
					return
				}
			case "error":
				if streamErr == "" {
					streamErr = ev.Content
				} else if ev.Content != "" {
					streamErr += "\n" + ev.Content
				}
			}
			flushSSE(flusher)
		}
	}
}

// writeSSE writes one SSE frame, returning false when the write failed (client
// gone, or the server write deadline lapsed). A failed write means the handler
// MUST stop immediately: with an absolute http.Server.WriteTimeout, a stalled
// client would otherwise keep the handler (and the session stripe lock plus
// the global concurrency slot) pinned forever.
func writeSSE(w http.ResponseWriter, rc *http.ResponseController, format string, args ...interface{}) bool {
	if rc != nil {
		// Reset the write deadline before each frame so long agentic streams
		// are not cut off by the server's absolute WriteTimeout, while a
		// stalled client still fails the write and releases the handler.
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	}
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return false
	}
	return true
}

func flushSSE(flusher http.Flusher) {
	if flusher != nil {
		flusher.Flush()
	}
}

// abortStreamedSession cancels the in-flight generation for a streaming
// session whose client connection died mid-stream, so the agent loop does not
// keep running (and blocking on the unconsumed events channel) after the
// handler has returned and released the concurrency slot.
func (s *Server) abortStreamedSession(sessionID string) {
	slog.Info("SSE write failed, aborting session", "session_id", sessionID)
	s.cancelSession(sessionID)
}

// writeJSONResponse accumulates events and writes a single JSON response.
func writeJSONResponse(genCtx context.Context, s *Server, w http.ResponseWriter, events <-chan engine.StreamEvent, sessionID string, req ChatRequest, sess *engine.Session, saved *reflectsession.Session, start time.Time) {
	var response strings.Builder
	var totalIn, totalOut, turns int
	var streamErr, stopReason string
	var droppedQueued int
	var notice string

	for ev := range events {
		switch ev.Type {
		case "content":
			response.WriteString(ev.Content)
		case "usage":
			if ev.Usage != nil {
				totalIn += ev.Usage.PromptTokens
				totalOut += ev.Usage.CompletionTokens
				turns++
			}
		case "done":
			stopReason = unfinished(ev)
		case "notice":
			// Queued-prompt cap drop: surface in response
			// metadata below; the delivered response itself
			// stays a success (never folded into streamErr).
			droppedQueued += ev.DroppedQueuedPrompts
			if ev.Content != "" {
				notice = ev.Content
			}
		case "error":
			if streamErr == "" {
				streamErr = ev.Content
			} else if ev.Content != "" {
				streamErr += "\n" + ev.Content
			}
		}
	}

	// http.Server.WriteTimeout counts from the start of the request, so by now
	// it may be over and the finished answer would be lost. Start it again.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(sseWriteTimeout))

	if saveErr := persistDaemonSession(req, sess, saved); saveErr != nil {
		slog.Error("persist session failed", "err", saveErr, "session_id", sessionID)
		writeSessionSaveError(w, saveErr)
		return
	}
	s.trackSession(sessionID, req, saved, start, turns)
	w.Header().Set("X-Reflect-Session-ID", sessionID)

	if genCtx.Err() != nil {
		stopReason, streamErr = string(engine.StopCancelled), ""
	}
	if streamErr != "" {
		slog.Error("chat generation failed", "err", streamErr, "session_id", sessionID)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: streamErr})
		return
	}

	writeJSON(w, http.StatusOK, ChatResponse{
		SessionID:            sessionID,
		Response:             response.String(),
		TokensIn:             totalIn,
		TokensOut:            totalOut,
		TurnsTaken:           turns,
		Duration:             time.Since(start).Round(time.Millisecond).String(),
		DroppedQueuedPrompts: droppedQueued,
		Notice:               notice,
		StopReason:           stopReason,
	})
}

// unfinished returns the stop reason of a "done" event that left the request
// unfinished, else "".
func unfinished(ev engine.StreamEvent) string {
	if ev.Incomplete() == nil {
		return ""
	}
	return string(ev.StopReason)
}

func validSessionID(id string) bool {
	return reflectsession.ValidID(id)
}

// CancelRequest is the JSON body for POST /v1/cancel.
type CancelRequest struct {
	SessionID string `json:"session_id"`
}

// handleCancel aborts the in-flight generation for a session (H10). It must
// not take the per-session stripe lock: handleChat holds that lock for the
// whole generation, so taking it here would deadlock.
func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	var req CancelRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session_id is required"})
		return
	}
	if !validSessionID(sessionID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	if !s.cancelSession(sessionID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no active generation for session"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
}

// SteerRequest is the JSON body for POST /v1/sessions/{id}/steer and
// POST /v1/sessions/{id}/follow-up. Mode selects the typed delivery lane
// (G09): "" or "steer" splices guidance into the in-flight generation
// (legacy behaviour, unchanged); "follow_up" queues the message for
// delivery as the next turn after the current run ends
// (Session.FollowUp); "enqueue" queues a plain next-turn prompt
// (Session.EnqueuePrompt). The aliases "followup"/"follow-up" normalize to
// "follow_up". On the follow-up route the default mode is "follow_up".
type SteerRequest struct {
	Message string `json:"message"`
	Mode    string `json:"mode,omitempty"`
}

// normalizeQueueMode maps a request mode string onto its typed lane.
// def applies when raw is empty (steer on the steer route, follow_up on
// the follow-up route). ok is false for an unrecognized mode.
func normalizeQueueMode(raw string, def streaming.QueueMode) (mode streaming.QueueMode, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return def, true
	case string(streaming.QueueSteer):
		return streaming.QueueSteer, true
	case string(streaming.QueueFollowUp), "followup", "follow-up":
		return streaming.QueueFollowUp, true
	case string(streaming.QueueEnqueue):
		return streaming.QueueEnqueue, true
	}
	return "", false
}

// handleSteer splices a guidance message into the in-flight generation for a
// session (mode=steer, the default) or queues it for after the run
// (mode=follow_up|enqueue). See handleQueuedMessage.
func (s *Server) handleSteer(w http.ResponseWriter, r *http.Request) {
	s.handleQueuedMessage(w, r, streaming.QueueSteer)
}

// handleFollowUp queues a message for delivery after the in-flight
// generation ends (default mode=follow_up; mode=enqueue also accepted).
// Delivery happens at run end inside the original /v1/chat request: the
// daemon drains the follow-up/enqueue lanes and runs each queued prompt as
// a successive turn in the same response (streamWithQueuedTurns). Like
// handleSteer it must not take the per-session stripe lock.
func (s *Server) handleFollowUp(w http.ResponseWriter, r *http.Request) {
	s.handleQueuedMessage(w, r, streaming.QueueFollowUp)
}

// handleQueuedMessage is the shared producer for steer/follow_up/enqueue
// delivery. Auth and rate limiting are identical on both routes (the
// routes() registrations wrap both handlers the same way). Behavior by
// mode:
//
//   - steer: queued on the generation's SteeringQueue, spliced between
//     tool batches mid-run. 200 {"steered":true} (unchanged legacy shape).
//   - follow_up / enqueue: queued on the live session via
//     FollowUp/EnqueuePrompt for run-end delivery; 202 with the queue id.
//     404 when no generation is active (steer parity). In legacy
//     REFLECT_QUEUE_MODES=0 mode typed lanes are off — the engine loop
//     would splice the steering copy mid-run and strand the PromptQueue
//     copy — so the request is rejected 409 queue_modes_disabled instead
//     of silently misdelivering; steer remains available.
func (s *Server) handleQueuedMessage(w http.ResponseWriter, r *http.Request, defMode streaming.QueueMode) {
	id := r.PathValue("id")
	if id == "" || !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session id", Code: "invalid_id"})
		return
	}
	var req SteerRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "message is required", Code: "invalid_message"})
		return
	}
	mode, ok := normalizeQueueMode(req.Mode, defMode)
	if !ok {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("invalid mode %q: want steer, follow_up, or enqueue", req.Mode), Code: "invalid_mode"})
		return
	}
	if mode == streaming.QueueSteer {
		s.steerMu.Lock()
		sq := s.steerers[id]
		s.steerMu.Unlock()
		if sq == nil {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "no active generation for session", Code: "no_active_generation"})
			return
		}
		sq.Enqueue(streaming.SteeringMessage{Content: msg, Mode: streaming.QueueSteer})
		writeJSON(w, http.StatusOK, map[string]bool{"steered": true})
		return
	}
	if !engine.QueueModesEnabled() {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "typed queue modes are disabled (REFLECT_QUEUE_MODES=0): follow_up/enqueue unavailable, use mode=steer for in-run guidance", Code: "queue_modes_disabled"})
		return
	}
	sess := s.liveSession(id)
	if sess == nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "no active generation for session", Code: "no_active_generation"})
		return
	}
	var queueID string
	if mode == streaming.QueueFollowUp {
		queueID = sess.FollowUp(msg)
	} else {
		queueID = sess.EnqueuePrompt(msg)
	}
	if queueID == "" {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to queue prompt on session", Code: "queue_unavailable"})
		return
	}
	if mode == streaming.QueueFollowUp {
		writeJSON(w, http.StatusAccepted, map[string]any{"follow_up_queued": true, "mode": string(streaming.QueueFollowUp), "id": queueID})
	} else {
		writeJSON(w, http.StatusAccepted, map[string]any{"enqueued": true, "mode": string(streaming.QueueEnqueue), "id": queueID})
	}
}

func newSessionID() (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	return "daemon-" + hex.EncodeToString(entropy[:]), nil
}

func canonicalSessionCWD(cwd string) (string, error) {
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", canonical)
	}
	return canonical, nil
}

func (s *Server) sessionLock(id string) *sync.Mutex {
	// FNV-1a is sufficient here: the hash only selects a synchronization
	// stripe; session IDs remain validated and are never trusted as paths.
	const offset64 = uint64(14695981039346656037)
	const prime64 = uint64(1099511628211)
	hash := offset64
	for i := 0; i < len(id); i++ {
		hash ^= uint64(id[i])
		hash *= prime64
	}
	return &s.sessionLocks[hash%uint64(len(s.sessionLocks))]
}

func persistDaemonSession(req ChatRequest, sess *engine.Session, saved *reflectsession.Session) error {
	wal := sess.Persistence().WAL()
	mark := wal.Mark()
	// Keep the durable record across both stream writes. It carries the store's
	// revision and metadata owned by other frontends and delegated agents.
	if saved.Name == "" {
		saved.Name = sess.JournalTitle()
		if j := sess.Persistence().Journal(); j != nil && saved.Name != "" {
			j.AppendSessionTitle(saved.Name)
		}
	}
	saved.Model = sess.Model()
	saved.Provider = sess.Provider()
	saved.Agent = req.Agent
	saved.CWD = req.CWD
	saved.WorkMode = string(sess.WorkMode())
	saved.SpentUSD = sess.SpentUSD()
	usage := sess.CostValue().Snapshot()
	saved.PromptTokens, saved.CompletionTokens = usage.PromptTokens, usage.CompletionTokens
	saved.CacheReadTokens, saved.CacheWriteTokens = usage.CacheReadTokens, usage.CacheWriteTokens
	saved.Messages = reflectsession.FromRuntimeMessages(sess.RawMessages())
	saved.Events = sess.JournalWire()
	if err := reflectsession.Save(saved); err != nil {
		return err
	}
	wal.RemoveSaved(mark)
	return nil
}

func sessionSaveError(err error) (int, ErrorResponse) {
	if errors.Is(err, reflectsession.ErrWriteConflict) {
		return http.StatusConflict, ErrorResponse{Error: "session changed during this turn", Code: "session_write_conflict"}
	}
	return http.StatusInternalServerError, ErrorResponse{Error: "session persistence failed"}
}

func writeSessionSaveError(w http.ResponseWriter, err error) {
	status, detail := sessionSaveError(err)
	writeJSON(w, status, detail)
}

func (s *Server) trackSession(id string, req ChatRequest, previous *reflectsession.Session, startedAt time.Time, turns int) {
	createdAt := startedAt
	if previous != nil && !previous.CreatedAt.IsZero() {
		createdAt = previous.CreatedAt
	}
	if current, ok := s.sessions.Load(id); ok {
		if active, activeOK := current.(*Session); activeOK {
			turns += active.Turns
		}
	}
	s.sessions.Store(id, &Session{
		ID:        id,
		CreatedAt: createdAt,
		LastUsed:  time.Now(),
		Turns:     turns,
		CWD:       req.CWD,
		Agent:     req.Agent,
	})
	// The sessions map is a soft in-memory index (durable state lives in the
	// on-disk session store) — bounding it prevents unbounded growth across a
	// long-lived daemon lifetime (LOW finding). Drop the oldest entries once
	// the cap is exceeded; LastUsed is recomputed on each trackSession call.
	s.evictStaleSessions(maxTrackedSessions)
}

// maxTrackedSessions caps the in-memory session index (LOW finding: the map
// previously grew without bound over the daemon lifetime). Durability is
// unaffected — this only backs GET /v1/sessions and per-session turn counts.
const maxTrackedSessions = 1000

// evictStaleSessions trims the in-memory session index to at most `maxKeep`
// entries, dropping the ones with the oldest LastUsed (ties broken by ID for
// determinism). It is safe to call concurrently with ongoing Store/Load.
func (s *Server) evictStaleSessions(maxKeep int) {
	var entries []struct {
		id string
		s  *Session
	}
	s.sessions.Range(func(k, v any) bool {
		id, _ := k.(string)
		sess, _ := v.(*Session)
		if id == "" || sess == nil {
			return true
		}
		entries = append(entries, struct {
			id string
			s  *Session
		}{id: id, s: sess})
		return true
	})
	if len(entries) <= maxKeep {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].s.LastUsed.Equal(entries[j].s.LastUsed) {
			return entries[i].s.LastUsed.Before(entries[j].s.LastUsed)
		}
		return entries[i].id < entries[j].id
	})
	for i := 0; i < len(entries)-maxKeep; i++ {
		s.sessions.Delete(entries[i].id)
	}
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("scope") == "saved" {
		listSavedSessions(w)
		return
	}
	var sessions []*Session
	s.sessions.Range(func(_, v any) bool {
		if sess, ok := v.(*Session); ok {
			sessions = append(sessions, sess)
		}
		return true
	})
	if sessions == nil {
		sessions = []*Session{}
	}
	writeJSON(w, http.StatusOK, sessions)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writePIDFile() error {
	dir := pidDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		PID          int    `json:"pid"`
		Addr         string `json:"addr"`
		StartedAt    string `json:"started_at"`
		AuthRequired bool   `json:"auth_required"`
	}{
		PID:          os.Getpid(),
		Addr:         s.addr,
		StartedAt:    s.startedAt.Format(time.RFC3339),
		AuthRequired: s.apiKey != "",
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "daemon.json"), append(data, '\n'), 0o600)
}

func (s *Server) removePIDFile() error {
	return os.Remove(filepath.Join(pidDir(), "daemon.json"))
}

func pidDir() string {
	return storage.DaemonRunDir()
}
