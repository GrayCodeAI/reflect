package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/session"
)

func listSavedSessions(w http.ResponseWriter) {
	entries, err := session.List()
	if err != nil {
		slog.Error("list persisted sessions failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "session list failed"})
		return
	}
	type summary struct {
		Name            string    `json:"name,omitempty"`
		ID              string    `json:"id"`
		ParentSessionID string    `json:"parent_session_id,omitempty"`
		Preview         string    `json:"preview,omitempty"`
		Model           string    `json:"model,omitempty"`
		CWD             string    `json:"cwd,omitempty"`
		UpdatedAt       time.Time `json:"updated_at"`
	}
	out := make([]summary, 0, len(entries))
	for _, entry := range entries {
		out = append(out, summary{
			ID:              entry.ID,
			ParentSessionID: entry.ParentSessionID,
			Name:            entry.Name,
			Preview:         entry.Preview,
			Model:           entry.Model,
			CWD:             entry.CWD,
			UpdatedAt:       entry.UpdatedAt,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleGetSession handles GET /v1/sessions/{id} — get session detail.
func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "session id is required",
			Code:  "missing_id",
		})
		return
	}
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "invalid session id",
			Code:  "invalid_id",
		})
		return
	}

	sess, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}

	// Count tool calls across all messages
	toolCalls := 0
	for _, msg := range sess.Messages {
		toolCalls += len(msg.ToolUse)
	}

	writeJSON(w, http.StatusOK, SessionDetailResponse{
		ID:              sess.ID,
		ParentSessionID: sess.ParentSessionID,
		BranchSummary:   sess.BranchSummary,
		CreatedAt:       sess.CreatedAt,
		UpdatedAt:       sess.UpdatedAt,
		Model:           sess.Model,
		Provider:        sess.Provider,
		Agent:           sess.Agent,
		CWD:             sess.CWD,
		Name:            sess.Name,
		MessageCount:    len(sess.Messages),
		ToolCalls:       toolCalls,
	})
}

// handleGetMessages handles GET /v1/sessions/{id}/messages — get session messages with pagination.
func (s *Server) handleGetMessages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "session id is required",
			Code:  "missing_id",
		})
		return
	}
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "invalid session id",
			Code:  "invalid_id",
		})
		return
	}

	// Parse pagination params
	offset := 0
	limit := 50
	if v := r.URL.Query().Get("offset"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed >= 0 {
			offset = parsed
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	const maxLimit = 10000
	if limit > maxLimit {
		limit = maxLimit
	}

	sess, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}

	total := len(sess.Messages)

	// Slice messages by offset/limit
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}

	messages := make([]MessageResponse, 0, end-start)
	for _, msg := range sess.Messages[start:end] {
		mr := MessageResponse{
			Role:    msg.Role,
			Content: msg.Content,
		}
		if s.browser && s.browserImages != nil && msg.Role == "user" {
			for index, src := range msg.Images {
				if _, _, ok := splitStoredImage(src); ok {
					mr.Images = append(mr.Images, index)
				}
			}
		}
		if len(msg.ToolUse) > 0 {
			mr.ToolUse = msg.ToolUse
		}
		if len(msg.ToolResults) > 0 {
			mr.ToolResult = msg.ToolResults
		}
		messages = append(messages, mr)
	}

	writeJSON(w, http.StatusOK, PaginatedResponse{
		Data:    messages,
		Total:   total,
		Offset:  offset,
		Limit:   limit,
		HasMore: end < total,
	})
}

func writeSessionLoadError(w http.ResponseWriter, id string, err error) {
	if errors.Is(err, session.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{
			Error: "session not found",
			Code:  "not_found",
		})
		return
	}
	slog.Error("load persisted session failed", "err", err, "session_id", id)
	writeJSON(w, http.StatusInternalServerError, ErrorResponse{
		Error: "session load failed",
		Code:  "session_load_failed",
	})
}

// handleDeleteSession handles DELETE /v1/sessions/{id} — delete a session.
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "session id is required",
			Code:  "missing_id",
		})
		return
	}

	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "invalid session id: use 1-128 alphanumeric, dash, underscore, or dot characters",
			Code:  "invalid_id",
		})
		return
	}

	lock := s.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()

	if err := session.Delete(id); err != nil {
		if errors.Is(err, session.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "session not found", Code: "not_found"})
			return
		}
		slog.Error("delete persisted session failed", "err", err, "session_id", id)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "session deletion failed", Code: "session_delete_failed"})
		return
	}

	if s.browserTerminals != nil {
		s.browserTerminals.CloseSession(id)
	}

	// Also remove from in-memory sessions map if present
	s.sessions.Delete(id)

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetSessionChildren(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{
			Error: "invalid session id",
			Code:  "invalid_id",
		})
		return
	}
	parent, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	children, err := collectSessionChildren(r.Context(), id, parent.CWD)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{
			Error: "child session lookup failed",
			Code:  "children_list_failed",
		})
		return
	}
	writeJSON(w, http.StatusOK, children)
}

func collectSessionChildren(ctx context.Context, parentID, repoDir string) ([]ChildSessionSummary, error) {
	entries, err := session.List()
	if err != nil {
		return nil, err
	}
	out := make([]ChildSessionSummary, 0)
	for _, entry := range entries {
		if entry.ParentSessionID != parentID {
			continue
		}
		summary := ChildSessionSummary{
			ID:              entry.ID,
			ParentSessionID: entry.ParentSessionID,
			Name:            entry.Name,
			CWD:             entry.CWD,
			Model:           entry.Model,
			UpdatedAt:       entry.UpdatedAt,
		}
		if full, loadErr := session.Load(entry.ID); loadErr == nil && full != nil {
			summary.BranchSummary = full.BranchSummary
			summary.MessageCount = len(full.Messages)
			if summary.Name == "" {
				summary.Name = full.Name
			}
			if summary.CWD == "" {
				summary.CWD = full.CWD
			}
		}
		if summary.CWD != "" {
			if wtInfo, wtErr := gitworktree.Inspect(ctx, repoDir, summary.CWD, ""); wtErr == nil && wtInfo.Exists {
				summary.Worktree = &wtInfo
			}
		}
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.Before(out[j].UpdatedAt)
	})
	return out, nil
}
