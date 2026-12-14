package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
)

const (
	sessionListDefaultLimit = 20
	sessionListMaxLimit     = 100
)

// SessionListInput configures paginated read-only session listing.
type SessionListInput struct {
	Limit       int    `json:"limit,omitempty"`
	Offset      int    `json:"offset,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	IncludeSub  bool   `json:"include_subagents,omitempty"`
	SessionName string `json:"name_contains,omitempty"`
}

// SessionListItem summarizes a persisted session without full log replay.
type SessionListItem struct {
	SessionID       string    `json:"session_id"`
	Name            string    `json:"name,omitempty"`
	CWD             string    `json:"cwd,omitempty"`
	Model           string    `json:"model,omitempty"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	Preview         string    `json:"preview,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// SessionListTool lists persisted sessions with pagination and filtering.
// Ported from DeepSeek-Harness session-query/tool-session-list.
type SessionListTool struct{}

func (SessionListTool) Name() string      { return "SessionList" }
func (SessionListTool) Aliases() []string { return []string{"session_list", "list_sessions"} }
func (SessionListTool) RiskLevel() string { return "low" }
func (SessionListTool) Description() string {
	return "List persisted coding sessions with pagination and optional workspace or title filtering."
}

func (SessionListTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"limit":             {Type: "integer", Description: "Maximum entries per page (1-100, default 20)"},
			"offset":            {Type: "integer", Description: "Zero-based pagination offset"},
			"workspace":         {Type: "string", Description: "Filter by workspace CWD prefix"},
			"include_subagents": {Type: "boolean", Description: "Include subagent sessions (default false)"},
			"name_contains":     {Type: "string", Description: "Optional case-insensitive title/name substring"},
		},
	}
}

func (t SessionListTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (SessionListTool) Execute(_ context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SessionListInput]("SessionList", input)
	if err != nil {
		return "", err
	}
	limit := p.Limit
	if limit == 0 {
		limit = sessionListDefaultLimit
	}
	if limit < 1 || limit > sessionListMaxLimit {
		return "", fmt.Errorf("SessionList: limit (%d) must be in [1, %d]", limit, sessionListMaxLimit)
	}
	if p.Offset < 0 {
		return "", fmt.Errorf("SessionList: offset (%d) must be >= 0", p.Offset)
	}

	entries, err := session.List()
	if err != nil {
		return "", fmt.Errorf("list sessions: %w", err)
	}
	wsFilter := strings.TrimSpace(p.Workspace)
	nameFilter := strings.ToLower(strings.TrimSpace(p.SessionName))

	items := make([]SessionListItem, 0, len(entries))
	for _, e := range entries {
		if !p.IncludeSub && e.ParentSessionID != "" {
			continue
		}
		if wsFilter != "" && !strings.HasPrefix(e.CWD, wsFilter) {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(e.Name), nameFilter) && !strings.Contains(strings.ToLower(e.Preview), nameFilter) {
			continue
		}
		items = append(items, SessionListItem{
			SessionID:       e.ID,
			Name:            e.Name,
			CWD:             e.CWD,
			Model:           e.Model,
			ParentSessionID: e.ParentSessionID,
			Preview:         e.Preview,
			UpdatedAt:       e.UpdatedAt,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].SessionID < items[j].SessionID
	})

	start := min(p.Offset, len(items))
	end := min(start+limit, len(items))
	raw, _ := json.MarshalIndent(map[string]any{
		"total":    len(items),
		"offset":   start,
		"limit":    limit,
		"sessions": items[start:end],
	}, "", "  ")
	return string(raw), nil
}

// SessionControlInput sends an attributed message to another session.
type SessionControlInput struct {
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
}

// SessionControlTool delivers an explicit inter-session message via the host
// session controller, rejecting self-delivery or empty messages.
// Ported from DeepSeek-Harness session/tool-session-control.
type SessionControlTool struct{}

func (SessionControlTool) Name() string { return "SessionControl" }
func (SessionControlTool) Aliases() []string {
	return []string{"session_control", "session_send_message"}
}
func (SessionControlTool) RiskLevel() string { return "medium" }
func (SessionControlTool) Description() string {
	return "Send a message to an independent session. Only use when the user explicitly asks to coordinate with another session."
}

func (SessionControlTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"session_id": {Type: "string", Description: "Target session ID"},
			"message":    {Type: "string", Description: "Non-empty message to deliver"},
		},
		Required: []string{"session_id", "message"},
	}
}

func (t SessionControlTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (SessionControlTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SessionControlInput]("SessionControl", input)
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(p.SessionID)
	msg := strings.TrimSpace(p.Message)
	if target == "" {
		return "", fmt.Errorf("SessionControl: session_id is required")
	}
	if msg == "" {
		return "", fmt.Errorf("SessionControl: message must contain non-whitespace text")
	}
	tc := GetToolContext(ctx)
	if tc == nil || tc.SessionSendFn == nil {
		return "", fmt.Errorf("SessionControl: session messaging controller is unavailable")
	}
	if err := tc.SessionSendFn(ctx, target, msg); err != nil {
		return "", err
	}
	out, _ := json.Marshal(map[string]string{
		"status":     "delivered",
		"session_id": target,
	})
	return string(out), nil
}
