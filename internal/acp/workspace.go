package acp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// WorkspaceFactory constructs an agent with its prompt, tools and permissions bound to cwd.
type WorkspaceFactory func(cwd string) (*engine.Session, error)

// NewWorkspaceServer enables durable session IDs, cold resume and per-session workspaces.
func NewWorkspaceServer(factory WorkspaceFactory) *Server {
	s := NewServer(nil)
	s.workspaceFactory = factory
	return s
}

type workspaceParams struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	// McpServers are the client's own MCP servers (see addClientMCP).
	McpServers []MCPServer `json:"mcpServers,omitempty"`
}

func resolveWorkspace(cwd string) (string, error) {
	if cwd == "" {
		cwd = "."
	}
	path, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace %q must be a directory", cwd)
	}
	return path, nil
}

func (s *Server) buildSession(cwd string) (*engine.Session, error) {
	if s.workspaceFactory == nil {
		return s.factory()
	}
	path, err := resolveWorkspace(cwd)
	if err != nil {
		return nil, err
	}
	return s.workspaceFactory(path)
}

// buildSessionForConsent builds a session with sessionID marked as the
// pending consent session, so extension-consent prompts triggered
// synchronously by the factory's component loaders are attributed to this
// session (see consent.go). The pending ID is cleared when the build
// returns; consent outside this window fails closed.
func (s *Server) buildSessionForConsent(sessionID, cwd string) (*engine.Session, error) {
	end := s.beginConsentBuild(sessionID)
	defer end()
	return s.buildSession(cwd)
}

func (s *Server) bindSession(id string, sess *engine.Session, record *session.Session) *acpSession {
	sess.SetPermissionFn(s.permissionFnFor(id, sess.PermSvc()))
	ask := func(ctx context.Context, input tool.AskUserInput) (string, error) {
		resp, ok := s.callContext(ctx, "session/askUser", map[string]any{"sessionId": id, "question": input.Question, "input": input}, 5*time.Minute)
		var answer struct {
			Answer *string `json:"answer"`
		}
		if !ok || resp.Error != nil || json.Unmarshal(resp.Result, &answer) != nil || answer.Answer == nil {
			return "", fmt.Errorf("client did not answer the question")
		}
		return *answer.Answer, nil
	}
	sess.SetAskUserFn(func(question string) (string, error) {
		return ask(context.Background(), tool.AskUserInput{Question: question})
	})
	sess.Tools().SetAskUserQuestionFn(ask)
	sess.SetPersistID(id)
	return &acpSession{sess: sess, record: record, retired: make(chan struct{})}
}

func (s *Server) register(id string, as *acpSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[id] != nil {
		return fmt.Errorf("session %q is already loaded", id)
	}
	if len(s.sessions) >= maxACPSessions {
		i := 0
		for i < len(s.order) && s.sessions[s.order[i]].cancel != nil {
			i++
		}
		if i == len(s.order) {
			return fmt.Errorf("all %d sessions are busy", maxACPSessions)
		}
		s.sessions[s.order[i]].retire()
		s.sessions[s.order[i]].lock.Release()
		delete(s.sessions, s.order[i])
		s.order = append(s.order[:i], s.order[i+1:]...)
	}
	s.order = append(s.order, id)
	s.sessions[id] = as
	return nil
}

func (s *Server) newID() string {
	if s.workspaceFactory != nil {
		return rand.Text()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return fmt.Sprintf("sess_%d", s.seq)
}

func (as *acpSession) persist() error {
	if as.record == nil {
		return nil
	}
	as.record.SpentUSD = as.sess.SpentUSD()
	usage := as.sess.CostValue().Snapshot()
	as.record.PromptTokens, as.record.CompletionTokens = usage.PromptTokens, usage.CompletionTokens
	as.record.CacheReadTokens, as.record.CacheWriteTokens = usage.CacheReadTokens, usage.CacheWriteTokens
	as.record.WorkMode = string(as.sess.WorkMode())
	as.record.Model = as.sess.Model()
	as.record.Provider = as.sess.Provider()
	as.record.CWD = as.sess.WorkingDir()
	as.record.Messages = session.FromRuntimeMessages(as.sess.RawMessages())
	as.record.Events = as.sess.JournalWire()
	return session.Save(as.record)
}

func (s *Server) handleSetWorkspace(msg rpcMessage) {
	var p workspaceParams
	if err := json.Unmarshal(msg.Params, &p); err != nil || p.CWD == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "a workspace directory is required")
		return
	}
	if s.workspaceFactory == nil {
		s.writeError(msg.ID, errCodeMethodNotFound, "workspace changes are unavailable")
		return
	}
	as, code, err := s.moveSession(p.SessionID, p.CWD)
	if err != nil {
		s.writeError(msg.ID, code, err.Error())
		return
	}
	s.reply(msg.ID, workspaceParams{SessionID: p.SessionID, CWD: as.sess.WorkingDir()})
}

// moveSession makes the idle, loaded session id work in cwd and returns it.
// An empty cwd, or the one it already has, changes nothing. On failure it
// returns the JSON-RPC error code.
func (s *Server) moveSession(id, cwd string) (*acpSession, int, error) {
	s.mu.Lock()
	as := s.sessions[id]
	busy := as != nil && as.cancel != nil
	s.mu.Unlock()
	if as == nil {
		return nil, errCodeInvalidParams, errors.New("an idle, loaded session is required")
	}
	if cwd == "" || s.workspaceFactory == nil {
		return as, 0, nil
	}
	if path, err := resolveWorkspace(cwd); err == nil && path == as.sess.WorkingDir() {
		return as, 0, nil
	}
	if busy {
		return nil, errCodeInvalidParams, errors.New("an idle, loaded session is required")
	}
	next, err := s.buildSessionForConsent(id, cwd)
	if err != nil {
		return nil, errCodeInvalidParams, err
	}
	// Apply controls before attaching the saved journal so a workspace move
	// never manufactures a second mode-change event.
	if err := next.SetWorkMode(as.sess.WorkMode()); err != nil {
		return nil, errCodeInvalidParams, err
	}
	if err := next.RestoreConversation(as.sess.RawMessages(), as.sess.JournalWire()); err != nil {
		return nil, errCodeInternal, err
	}
	next.RestoreSpendUSD(as.sess.SpentUSD())
	prevUsage := as.sess.CostValue().Snapshot()
	next.RestoreTokenCounts(prevUsage.PromptTokens, prevUsage.CompletionTokens, prevUsage.CacheReadTokens, prevUsage.CacheWriteTokens)
	problems := s.addClientMCP(next, as.mcp)
	record := *as.record
	updated := s.bindSession(id, next, &record)
	updated.lock, updated.mcp = as.lock, as.mcp
	if err := updated.persist(); err != nil {
		return nil, errCodeInternal, err
	}
	s.mu.Lock()
	s.sessions[id] = updated
	as.retire()
	s.mu.Unlock()
	s.reportMCP(id, problems)
	return updated, 0, nil
}

func lockSession(id string) (*session.LockFile, error) {
	if err := os.MkdirAll(storage.SessionsDir(), 0o750); err != nil {
		return nil, err
	}
	return session.AcquireLock(id)
}

func (s *Server) turnDone(params any) <-chan struct{} {
	obj, _ := params.(map[string]any)
	id, _ := obj["sessionId"].(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if as := s.sessions[id]; as != nil {
		return as.turnDone
	}
	return nil
}

func (s *Server) handleCloseSession(msg rpcMessage) {
	var p statusParams
	if json.Unmarshal(msg.Params, &p) != nil || p.SessionID == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "missing sessionId")
		return
	}
	s.mu.Lock()
	as := s.sessions[p.SessionID]
	if as != nil && as.cancel != nil {
		s.mu.Unlock()
		s.writeError(msg.ID, errCodeInvalidParams, "session has an active prompt")
		return
	}
	if as != nil {
		delete(s.sessions, p.SessionID)
		as.retire()
		s.order = slices.DeleteFunc(s.order, func(id string) bool { return id == p.SessionID })
		as.lock.Release()
	}
	s.mu.Unlock()
	s.reply(msg.ID, map[string]string{"sessionId": p.SessionID})
}

// retire wakes journal readers bound to this engine instance. Called once with
// the server mutex held when it is removed or replaced.
func (as *acpSession) retire() {
	if as.retired != nil {
		close(as.retired)
	}
}
