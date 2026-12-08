package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

type browserPrompt struct {
	ID         string                    `json:"id"`
	SessionID  string                    `json:"session_id"`
	Permission *policy.PermissionRequest `json:"permission,omitempty"`
	Question   *tool.AskUserInput        `json:"question,omitempty"`
}

type browserAnswer struct {
	Allow    *bool  `json:"allow,omitempty"`
	Selected []int  `json:"selected,omitempty"`
	Text     string `json:"text,omitempty"`
	Dismiss  bool   `json:"dismiss,omitempty"`
}

func (a browserAnswer) answer(p browserPrompt) (string, error) {
	text := strings.TrimSpace(a.Text)
	if p.Permission != nil {
		if a.Allow == nil || len(a.Selected) != 0 || text != "" || a.Dismiss {
			return "", errors.New("choose allow or deny")
		}
		return "", nil
	}
	q := p.Question
	if q == nil || a.Allow != nil {
		return "", errors.New("invalid answer")
	}
	if a.Dismiss {
		if text != "" || len(a.Selected) != 0 {
			return "", errors.New("dismissal cannot include an answer")
		}
		return "", nil
	}
	seen := make(map[int]bool)
	var answers []string
	for _, i := range a.Selected {
		if i < 0 || i >= len(q.Options) || seen[i] {
			return "", errors.New("select a listed option")
		}
		seen[i] = true
		answers = append(answers, q.Options[i])
	}
	if text != "" {
		if len(q.Options) > 0 && q.Other != nil && !*q.Other {
			return "", errors.New("free text is disabled for this question")
		}
		answers = append(answers, text)
	}
	if len(answers) == 0 || (!q.MultiSelect && len(answers) > 1) {
		return "", errors.New("choose a valid number of answers")
	}
	return strings.Join(answers, "\n"), nil
}

type pendingBrowserPrompt struct {
	prompt browserPrompt
	ctx    context.Context
	turn   context.Context
	answer chan browserAnswer
}

func (p *pendingBrowserPrompt) active() bool {
	return p.ctx.Err() == nil && p.turn.Err() == nil
}

type browserEvent struct {
	name    string
	payload any
}

type browserTurn struct {
	ctx     context.Context
	session string
	events  chan browserEvent
	pending *sync.Map
}

func (t *browserTurn) ask(ctx context.Context, prompt browserPrompt) (browserAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	stop := context.AfterFunc(t.ctx, cancel)
	defer stop()
	id, err := newSessionID()
	if err != nil {
		return browserAnswer{}, err
	}
	prompt.ID, prompt.SessionID = id, t.session
	pending := &pendingBrowserPrompt{prompt: prompt, ctx: ctx, turn: t.ctx, answer: make(chan browserAnswer, 1)}
	t.pending.Store(id, pending)
	defer t.pending.Delete(id)
	select {
	case t.events <- browserEvent{"interaction", prompt}:
	case <-ctx.Done():
		return browserAnswer{}, ctx.Err()
	}
	defer func() {
		select {
		case t.events <- browserEvent{"interaction.closed", struct {
			ID string `json:"id"`
		}{id}}:
		case <-t.ctx.Done():
		}
	}()
	select {
	case result := <-pending.answer:
		if err := t.ctx.Err(); err != nil {
			return browserAnswer{}, err
		}
		return result, ctx.Err()
	case <-ctx.Done():
		return browserAnswer{}, ctx.Err()
	}
}

func (t *browserTurn) attach(session *engine.Session) {
	session.SetPermissionFn(func(req safety.PermissionRequest) {
		if req.Response == nil {
			return
		}
		ctx := req.Context
		if ctx == nil {
			ctx = t.ctx
		}
		answer, err := t.ask(ctx, browserPrompt{Permission: &req.PermissionRequest})
		// Only this single engine decision is answered. Remembered grants and
		// the session's autonomy tier continue to belong to the policy engine.
		req.Response <- err == nil && answer.Allow != nil && *answer.Allow
	})
	session.Tools().SetAskUserQuestionFn(func(ctx context.Context, question tool.AskUserInput) (string, error) {
		prompt := browserPrompt{Question: &question}
		result, err := t.ask(ctx, prompt)
		if err != nil {
			return "", err
		}
		if result.Dismiss {
			return "", errors.New("user dismissed the question")
		}
		return result.answer(prompt)
	})
}

func (s *Server) answerBrowserPrompt(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "http://"+r.Host {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "answer in the browser that opened this session"})
		return
	}
	id := r.PathValue("request")
	value, ok := s.browserPrompts.Load(id)
	pending, _ := value.(*pendingBrowserPrompt)
	if !ok || pending == nil || pending.prompt.SessionID != r.PathValue("id") || !pending.active() {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "request no longer pending"})
		return
	}
	var result browserAnswer
	if !decodeJSONBody(w, r, &result) {
		return
	}
	if _, err := result.answer(pending.prompt); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if !s.browserPrompts.CompareAndDelete(id, pending) || !pending.active() {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "request no longer pending"})
		return
	}
	pending.answer <- result
	w.WriteHeader(http.StatusNoContent)
}

func browserStatus(ev engine.StreamEvent) (string, bool) {
	switch ev.Type {
	case "tool_use", "tool_result":
		status := ev.ToolName
		if ev.ToolState != "" {
			status += " · " + string(ev.ToolState)
		}
		return status, ev.ToolName != ""
	case "thinking":
		return "Thinking…", true
	case "compact", "compact_start":
		return "Compacting context…", true
	default:
		return "", false
	}
}
