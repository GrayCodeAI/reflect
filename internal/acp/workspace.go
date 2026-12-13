package acp

import (
	"context"
	"crypto/rand"
	"encoding/json"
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
	// McpServers is the ACP v1 session/new client-supplied MCP server list.
	// Reflect hosts its own tools and does not adopt client MCP servers;
	// the field is accepted (spec-shaped clients must send it) and ignored.
	McpServers []json.RawMessage `json:"mcpServers"`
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
	s.mu.Lock()
	as := s.sessions[p.SessionID]
	busy := as != nil && as.cancel != nil
	s.mu.Unlock()
	if as == nil || busy {
		s.writeError(msg.ID, errCodeInvalidParams, "an idle, loaded session is required")
		return
	}
	next, err := s.buildSessionForConsent(p.SessionID, p.CWD)
	if err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, err.Error())
		return
	}
	// Apply controls before attaching the saved journal so a workspace move
	// never manufactures a second mode-change event.
	if err := next.SetWorkMode(as.sess.WorkMode()); err != nil {
		s.writeError(msg.ID, errCodeInvalidParams, err.Error())
		return
	}
	if err := next.RestoreConversation(as.sess.RawMessages(), as.sess.JournalWire()); err != nil {
		s.writeError(msg.ID, errCodeInternal, err.Error())
		return
	}
	next.RestoreSpendUSD(as.sess.SpentUSD())
	prevUsage := as.sess.CostValue().Snapshot()
	next.RestoreTokenCounts(prevUsage.PromptTokens, prevUsage.CompletionTokens, prevUsage.CacheReadTokens, prevUsage.CacheWriteTokens)
	record := *as.record
	updated := s.bindSession(p.SessionID, next, &record)
	updated.lock = as.lock
	if err := updated.persist(); err != nil {
		s.writeError(msg.ID, errCodeInternal, err.Error())
		return
	}
	s.mu.Lock()
	s.sessions[p.SessionID] = updated
	as.retire()
	s.mu.Unlock()
	s.reply(msg.ID, workspaceParams{SessionID: p.SessionID, CWD: next.WorkingDir()})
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
