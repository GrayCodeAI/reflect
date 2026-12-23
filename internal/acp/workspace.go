package acp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	as := &acpSession{sess: sess, record: record, retired: make(chan struct{})}
	as.calls.ids.used = earlierCalls(sess)
	sess.SetPermissionFn(s.permissionFnFor(id, as))
	sess.PermSvc().SetPromptTimeout(-1)
	ask := func(ctx context.Context, q tool.AskUserInput) (string, error) { return s.askUser(ctx, id, q) }
	sess.SetAskUserFn(func(question string) (string, error) {
		return ask(context.Background(), tool.AskUserInput{Question: question})
	})
	sess.Tools().SetAskUserQuestionFn(ask)
	sess.SetPersistID(id)
	return as
}

func (s *Server) register(id string, as *acpSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[id] != nil {
		return fmt.Errorf("session %q is already loaded", id)
	}
	if len(s.sessions) >= maxACPSessions {
		i := 0
		for i < len(s.order) && s.sessions[s.order[i]].busy() {
			i++
		}
		if i == len(s.order) {
			return fmt.Errorf("all %d sessions are busy", maxACPSessions)
		}
		s.sessions[s.order[i]].leaving = true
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

// persist saves the session as it is now, which can be in the middle of a turn.
func (as *acpSession) persist() error {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.record == nil {
		return nil
	}
	start := time.Now()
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
	err := session.Save(as.record)
	as.savedAt = time.Now()
	as.saveTook = as.savedAt.Sub(start)
	return err
}

// checkpointEvery is the shortest time between two saves of a running turn.
const checkpointEvery = 2 * time.Second

// checkpoint saves a running turn now and then, so that a crash loses little.
// Saving writes the whole session: the longer it takes, the rarer it gets.
// Failing is not fatal here, the turn's end saves again and reports it.
func (as *acpSession) checkpoint(now bool) {
	as.mu.Lock()
	due := now || time.Since(as.savedAt) >= max(checkpointEvery, 20*as.saveTook)
	as.mu.Unlock()
	if !due {
		return
	}
	if err := as.persist(); err != nil {
		slog.Warn("acp: save running turn", "error", err)
	}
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
	s.settle(as)
	defer func() {
		s.mu.Lock()
		as.leaving = s.sessions[id] != as
		s.mu.Unlock()
	}()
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
	as.mu.Lock()
	record := *as.record
	as.mu.Unlock()
	updated := s.bindSession(id, next, &record)
	updated.lock, updated.mcp = as.lock, as.mcp
	if record.ModelChosen {
		s.restoreModel(updated, as.sess.Provider(), as.sess.Model())
	}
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

// handleCloseSession unloads a session. ACP has it end a running turn, and
// closing a session that isn't open succeeds.
func (s *Server) handleCloseSession(msg rpcMessage) {
	var p statusParams
	if json.Unmarshal(msg.Params, &p) != nil || p.SessionID == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "missing sessionId")
		return
	}
	s.unload(p.SessionID, func() { s.reply(msg.ID, map[string]string{"sessionId": p.SessionID}) })
}

// unload removes a session, ends its work and then calls done, which may be
// after unload returns: other sessions don't wait for this one's turn.
func (s *Server) unload(id string, done func()) {
	s.mu.Lock()
	as := s.sessions[id]
	if as == nil {
		s.mu.Unlock()
		done()
		return
	}
	delete(s.sessions, id)
	s.order = slices.DeleteFunc(s.order, func(other string) bool { return other == id })
	as.retire()
	running := as.cancel != nil
	if running {
		as.cancel()
	}
	s.mu.Unlock()
	finish := func() {
		s.settle(as)
		as.lock.Release()
		done()
	}
	if running {
		s.handlers.Go(finish)
	} else {
		finish() // before the next request, which may open the session again
	}
}

// settle waits until nothing of the session is at work, giving up its title
// request. The caller made sure that no turn goes on.
func (s *Server) settle(as *acpSession) {
	s.mu.Lock()
	as.leaving = true
	if as.stopTitle != nil {
		as.stopTitle()
	}
	s.mu.Unlock()
	as.work.Wait()
}

// busy reports whether the session is doing something. The caller holds the
// server's mutex.
func (as *acpSession) busy() bool { return as.cancel != nil || as.stopTitle != nil }

// handleDeleteSession removes a session for good. ACP has it succeed when
// there is none.
func (s *Server) handleDeleteSession(msg rpcMessage) {
	var p statusParams
	if json.Unmarshal(msg.Params, &p) != nil || p.SessionID == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "missing sessionId")
		return
	}
	s.unload(p.SessionID, func() {
		if err := deleteSession(p.SessionID); err != nil {
			s.writeError(msg.ID, errCodeInternal, "delete session: "+err.Error())
			return
		}
		s.reply(msg.ID, map[string]any{})
	})
}

func deleteSession(id string) error {
	if session.ValidateID(id) != nil {
		return nil // no session has such an ID
	}
	lock, err := lockSession(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	if err := session.Delete(id); err != nil && !errors.Is(err, session.ErrNotFound) {
		return err
	}
	return nil
}

// maxTitle bounds the length of a title.
const maxTitle = 200

// handleSetTitle renames a session, open here or not.
func (s *Server) handleSetTitle(msg rpcMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
		Title     string `json:"title"`
	}
	if json.Unmarshal(msg.Params, &p) != nil || p.SessionID == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "a sessionId and a title are required")
		return
	}
	title := strings.Join(strings.Fields(p.Title), " ")
	if runes := []rune(title); len(runes) > maxTitle {
		title = string(runes[:maxTitle])
	}
	if title == "" {
		s.writeError(msg.ID, errCodeInvalidParams, "the title is empty")
		return
	}
	var err error
	if as := s.lookupSession(p.SessionID); as != nil {
		s.mu.Lock()
		if as.stopTitle != nil {
			as.stopTitle()
		}
		s.mu.Unlock()
		if err = errors.New("this session is not stored"); as.setTitle(title, true) {
			err = as.persist()
		}
	} else {
		err = renameSession(p.SessionID, title)
	}
	switch {
	case errors.Is(err, session.ErrNotFound):
		s.writeUnknownSession(msg.ID, p.SessionID)
	case err != nil:
		s.writeError(msg.ID, errCodeInternal, "rename session: "+err.Error())
	default:
		s.reply(msg.ID, map[string]any{"title": title})
	}
}

func renameSession(id, title string) error {
	if session.ValidateID(id) != nil {
		return session.ErrNotFound
	}
	lock, err := lockSession(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	return session.RenameTitle(id, title)
}

func (as *acpSession) untitled() bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.record != nil && as.record.Name == ""
}

// setTitle names the session, unless it has a name and replace is false.
func (as *acpSession) setTitle(title string, replace bool) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.record == nil || (as.record.Name != "" && !replace) {
		return false
	}
	as.record.Name = title
	return true
}

func (s *Server) titleChanged(sessionID, title string) {
	s.sessionUpdate(sessionID, map[string]any{"sessionUpdate": "session_info_update", "title": title})
}

// retire wakes journal readers bound to this engine instance. Called once with
// the server mutex held when it is removed or replaced.
func (as *acpSession) retire() {
	if as.retired != nil {
		close(as.retired)
	}
}
