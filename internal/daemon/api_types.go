package daemon

import (
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
)

// ChildSessionSummary summarizes a persisted child session and its optional
// preserved git worktree status for GET /v1/sessions/{id}/children and web UI.
type ChildSessionSummary struct {
	ID              string                    `json:"id"`
	ParentSessionID string                    `json:"parent_session_id"`
	Name            string                    `json:"name,omitempty"`
	BranchSummary   string                    `json:"branch_summary,omitempty"`
	CWD             string                    `json:"cwd,omitempty"`
	Model           string                    `json:"model,omitempty"`
	MessageCount    int                       `json:"message_count"`
	UpdatedAt       time.Time                 `json:"updated_at"`
	Worktree        *gitworktree.WorktreeInfo `json:"worktree,omitempty"`
}

// ChildDiffResponse returns git diff and worktree metadata for a child session.
type ChildDiffResponse struct {
	ChildID  string                    `json:"child_id"`
	ParentID string                    `json:"parent_id"`
	Branch   string                    `json:"branch,omitempty"`
	BaseRef  string                    `json:"base_ref,omitempty"`
	Diff     string                    `json:"diff"`
	Worktree *gitworktree.WorktreeInfo `json:"worktree,omitempty"`
}

// ChildMergeRequest selects the merge strategy for a child session branch.
type ChildMergeRequest struct {
	Strategy string `json:"strategy,omitempty"`
}

// ChildActionResponse describes the result of merging or dropping a child branch.
type ChildActionResponse struct {
	ChildID  string `json:"child_id"`
	ParentID string `json:"parent_id"`
	Action   string `json:"action"`
	Branch   string `json:"branch,omitempty"`
	Summary  string `json:"summary"`
}

// SpecMockupDiskEntry describes a spec's interactive mockups on disk (whether
// or not a preview server is currently running).
type SpecMockupDiskEntry struct {
	Slug     string   `json:"slug"`
	Files    []string `json:"files"`
	Approved bool     `json:"approved"`
	Notes    string   `json:"notes,omitempty"`
	URL      string   `json:"url,omitempty"`
	Running  bool     `json:"running"`
}

// SpecMockupsResponse bundles running loopback preview servers and disk mockups.
type SpecMockupsResponse struct {
	Previews interface{}           `json:"previews"`
	Specs    []SpecMockupDiskEntry `json:"specs"`
}

// SpecMockupOpenRequest requests starting/ensuring an isolated loopback server.
type SpecMockupOpenRequest struct {
	Slug string `json:"slug"`
}

// ErrorResponse is the standard error envelope.
type ErrorResponse struct {
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
	Details string `json:"details,omitempty"`
}

// PaginatedResponse wraps paginated list results.
type PaginatedResponse struct {
	Data    interface{} `json:"data"`
	Total   int         `json:"total"`
	Offset  int         `json:"offset"`
	Limit   int         `json:"limit"`
	HasMore bool        `json:"has_more"`
}

// SessionDetailResponse is the response for GET /v1/sessions/{id}.
type SessionDetailResponse struct {
	ID              string    `json:"id"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	BranchSummary   string    `json:"branch_summary,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	Model           string    `json:"model"`
	Provider        string    `json:"provider"`
	Agent           string    `json:"agent,omitempty"`
	CWD             string    `json:"cwd"`
	Name            string    `json:"name"`
	MessageCount    int       `json:"message_count"`
	ToolCalls       int       `json:"tool_calls"`
}

// MessageResponse is a message in GET /v1/sessions/{id}/messages.
type MessageResponse struct {
	Role       string      `json:"role"`
	Content    string      `json:"content,omitempty"`
	ToolUse    interface{} `json:"tool_use,omitempty"`
	ToolResult interface{} `json:"tool_results,omitempty"`
	Images     []int       `json:"images,omitempty"` // inline raster indices in this session message
}

// StatsResponse is the response for GET /v1/stats.
type StatsResponse struct {
	TotalSessions  int             `json:"total_sessions"`
	TotalMessages  int             `json:"total_messages"`
	TotalToolCalls int             `json:"total_tool_calls"`
	TotalCostUSD   float64         `json:"total_cost_usd"`
	Unpriced       bool            `json:"unpriced,omitempty"` // a model without a listed price isn't in the costs
	ActiveDays     int             `json:"active_days"`
	Models         []ModelStatResp `json:"models"`
}

// ModelStatResp is per-model statistics within StatsResponse.
type ModelStatResp struct {
	Model    string  `json:"model"`
	Requests int     `json:"requests"`
	CostUSD  float64 `json:"cost_usd"`
	Unpriced bool    `json:"unpriced,omitempty"`
}
