package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/tool"
)

// The fields of the form that asks a question. Clients that know the "__other"
// ending offer it as the choice to write something else.
const (
	fieldAnswer = "answer"
	fieldOther  = "answer__other"
)

// askUser puts a model's question to the user and waits for the answer until
// the turn ends. Clients without forms get reflect's own session/askUser.
func (s *Server) askUser(ctx context.Context, sessionID string, q tool.AskUserInput) (string, error) {
	if s.clientForms.Load() {
		return s.askForm(ctx, sessionID, q)
	}
	resp, ok := s.callContext(ctx, "session/askUser", map[string]any{"sessionId": sessionID, "question": q.Question, "input": q}, 0)
	var answer struct {
		Answer *string `json:"answer"`
	}
	if !ok || resp.Error != nil || json.Unmarshal(resp.Result, &answer) != nil || answer.Answer == nil {
		return "", errors.New("client did not answer the question")
	}
	return *answer.Answer, nil
}

// askForm asks through ACP's elicitation/create.
func (s *Server) askForm(ctx context.Context, sessionID string, q tool.AskUserInput) (string, error) {
	resp, ok := s.callContext(ctx, "elicitation/create", map[string]any{
		"sessionId": sessionID, "mode": "form", "message": q.Question, "requestedSchema": questionForm(q),
	}, 0)
	if !ok || resp.Error != nil {
		return "", errors.New("client did not answer the question")
	}
	var reply struct {
		Action  string                     `json:"action"`
		Content map[string]json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &reply); err != nil {
		return "", fmt.Errorf("client sent an answer reflect can't read: %w", err)
	}
	if reply.Action != "accept" {
		return "", errors.New(nonEmpty(q.CancelMessage, "the user dismissed the question"))
	}
	answer := formAnswer(reply.Content)
	if answer == "" {
		return "", errors.New("the user sent the form without an answer")
	}
	return answer, nil
}

// questionForm is the schema of the form: a choice, several, or free text.
func questionForm(q tool.AskUserInput) map[string]any {
	field := map[string]any{"type": "string", "title": "Answer"}
	fields := map[string]any{fieldAnswer: field}
	required := []string{fieldAnswer}
	if len(q.Options) > 0 {
		if q.MultiSelect {
			field["type"] = "array"
			field["items"] = map[string]any{"type": "string", "enum": q.Options}
		} else {
			field["enum"] = q.Options
		}
		if q.Other == nil || *q.Other {
			fields[fieldOther] = map[string]any{"type": "string", "title": "Other answer"}
			required = []string{}
		}
	}
	return map[string]any{"type": "object", "properties": fields, "required": required}
}

// formAnswer joins what the user chose and wrote.
func formAnswer(content map[string]json.RawMessage) string {
	var parts []string
	for _, field := range []string{fieldAnswer, fieldOther} {
		var one string
		var many []string
		if json.Unmarshal(content[field], &one) == nil {
			many = []string{one}
		} else {
			_ = json.Unmarshal(content[field], &many)
		}
		parts = append(parts, many...)
	}
	parts = slices.DeleteFunc(parts, func(s string) bool { return strings.TrimSpace(s) == "" })
	return strings.Join(parts, ", ")
}
