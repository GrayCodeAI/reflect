package daemon

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/stt"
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
		store := superagent.NewFileStore(filepath.Join(storage.StateDir(), "superagent", "state.json"))
		eng, err := superagent.NewPersistentEngine(superagent.Policy{
			AcceptMode: superagent.ModeRecordOnly,
		}, store)
		if err != nil {
			eng = superagent.NewEngine(superagent.Policy{
				AcceptMode: superagent.ModeRecordOnly,
			})
		}
		s.dsh.engine = eng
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

// handleResolveSuperagentAttention handles POST /v1/superagent/attention/{id}/resolve,
// recording an operator approval, reply, acknowledgment, or dismissal on a ticket.
func (s *Server) handleResolveSuperagentAttention(w http.ResponseWriter, r *http.Request) {
	ticketID := strings.TrimSpace(r.PathValue("id"))
	if ticketID == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "ticket id is required", Code: "invalid_id"})
		return
	}
	var body struct {
		Action string `json:"action"`
		Note   string `json:"note"`
		Actor  string `json:"actor"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON body", Code: "invalid_body"})
		return
	}
	st := s.ensureDSHState()
	st.mu.Lock()
	eng := st.engine
	st.mu.Unlock()
	if err := eng.ResolveTicket(ticketID, body.Action, body.Note, body.Actor); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error(), Code: "resolve_failed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"resolved":  true,
		"ticket_id": ticketID,
		"action":    body.Action,
	})
}

const maxVoiceUploadBytes = 10 << 20 // 10 MiB

// handleSessionVoice handles POST /v1/sessions/{id}/voice, accepting a bounded
// base64-encoded audio clip (JSON) and returning the transcript via internal/stt.
func (s *Server) handleSessionVoice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session id", Code: "invalid_id"})
		return
	}
	var req struct {
		AudioBase64 string `json:"audio_base64"`
		Format      string `json:"format"`
		Language    string `json:"language"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxVoiceUploadBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid voice payload", Code: "invalid_body"})
		return
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.AudioBase64))
	if err != nil || len(raw) == 0 {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "audio_base64 must contain non-empty base64 audio", Code: "invalid_audio"})
		return
	}
	ext := ".wav"
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(req.Format), ".")) {
	case "mp3":
		ext = ".mp3"
	case "ogg", "oga":
		ext = ".ogg"
	case "m4a":
		ext = ".m4a"
	case "webm":
		ext = ".webm"
	}
	tmpDir, err := os.MkdirTemp("", "reflect-daemon-voice-*")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "temp dir unavailable", Code: "internal_error"})
		return
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	audioPath := filepath.Join(tmpDir, "clip"+ext)
	if err := os.WriteFile(audioPath, raw, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to stage audio", Code: "internal_error"})
		return
	}
	transcript, backend, err := stt.TranscribeWithFallback(r.Context(), audioPath, req.Language)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: err.Error(), Code: "stt_unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": id,
		"backend":    backend,
		"transcript": transcript,
	})
}
