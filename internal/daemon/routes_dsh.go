package daemon

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/superagent"
	"github.com/GrayCodeAI/reflect/internal/webhook"
)

type dshDaemonState struct {
	once   sync.Once
	mu     sync.Mutex
	secret string
	engine *superagent.Engine
	replay *webhook.ReplayCache
}

func (s *Server) ensureDSHState() *dshDaemonState {
	if s.dsh == nil {
		s.dsh = &dshDaemonState{}
	}
	s.dsh.once.Do(func() {
		s.dsh.secret = strings.TrimSpace(os.Getenv("REFLECT_GITHUB_WEBHOOK_SECRET"))
		s.dsh.engine = superagent.NewEngine(superagent.Policy{
			AcceptMode: superagent.ModeRecordOnly,
		})
		s.dsh.replay = webhook.NewReplayCache(webhook.DefaultReplayCap)
	})
	return s.dsh
}

// ConfigureWebhook configures the signed webhook secret and intake policy for
// testing or programmatic daemon setup.
func (s *Server) ConfigureWebhook(secret string, policy superagent.Policy) {
	st := s.ensureDSHState()
	st.mu.Lock()
	st.secret = secret
	st.engine.SetPolicy(policy)
	st.mu.Unlock()
}

// handleGetSessionOutline handles GET /v1/sessions/{id}/outline, returning
// DSH session-turn-outline and client-ui-stats metrics without scanning full messages.
func (s *Server) handleGetSessionOutline(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session id", Code: "invalid_id"})
		return
	}
	sess, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	snap := eventlog.ProjectTurnOutlineFromWire(sess.Events)
	// Fallback outline projection from legacy messages when an older v0 session has no event spine.
	if len(snap.Turns) == 0 && len(sess.Messages) > 0 {
		turn := 0
		for i, m := range sess.Messages {
			if m.Role == "user" && len(m.ToolResults) == 0 {
				turn++
				resp := ""
				if i+1 < len(sess.Messages) && sess.Messages[i+1].Role == "assistant" {
					resp = sess.Messages[i+1].Content
				}
				snap.Turns = append(snap.Turns, eventlog.TurnOutlineEntry{
					Turn:     turn,
					Prompt:   m.Content,
					Response: resp,
				})
			}
		}
		snap.Stats.Turns = len(snap.Turns)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, snap)
}

// handleExportSession handles GET /v1/sessions/{id}/export?format=zip|markdown.
func (s *Server) handleExportSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session id", Code: "invalid_id"})
		return
	}
	sess, err := session.Load(id)
	if err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "zip"
	}

	switch format {
	case "zip":
		data, err := session.ExportSessionZIP(sess, session.ExportZIPOptions{
			RedactSecrets:    true,
			IncludeSubagents: true,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "zip export failed", Code: "export_failed"})
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, id))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	case "markdown", "md":
		exp := session.NewSessionExporter()
		exp.RedactSecrets = true
		md, err := exp.Export(session.ConvertSessionForExport(sess), session.FormatMarkdown)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "markdown export failed", Code: "export_failed"})
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.md"`, id))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(md))
	default:
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "unsupported export format (want zip or markdown)", Code: "invalid_format"})
	}
}

// handleWebhookTrigger handles POST /v1/webhooks/trigger, verifying HMAC-SHA256
// signatures and dispatching verified events into the superagent intake engine.
func (s *Server) handleWebhookTrigger(w http.ResponseWriter, r *http.Request) {
	st := s.ensureDSHState()
	st.mu.Lock()
	secret := st.secret
	eng := st.engine
	replay := st.replay
	st.mu.Unlock()

	h := webhook.GitHubHandler(webhook.Config{
		Secret: secret,
		Engine: eng,
		Replay: replay,
	})
	h(w, r)
}

// handleSuperagentAttention handles GET /v1/superagent/attention, surfacing only
// tickets currently awaiting human decisions or unblocked input.
func (s *Server) handleSuperagentAttention(w http.ResponseWriter, _ *http.Request) {
	st := s.ensureDSHState()
	st.mu.Lock()
	eng := st.engine
	st.mu.Unlock()
	items := eng.AttentionQueue()
	if items == nil {
		items = []superagent.AttentionItem{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"count": len(items),
	})
}
