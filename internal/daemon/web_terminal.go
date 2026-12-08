package daemon

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/terminal"
	"github.com/charmbracelet/x/ansi"
)

type webTerminal struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Alive     bool      `json:"alive"`
	ExitCode  int       `json:"exit_code"`
}

func (s *Server) webTerminals(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionID(id) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session ID"})
		return
	}
	if _, err := session.Load(id); err != nil {
		writeSessionLoadError(w, id, err)
		return
	}
	ref := r.PathValue("terminal")
	enabled := s.browserTerminals != nil && s.browserTerminalAccess != nil && s.browserTerminalAccess()
	if ref == "" {
		result := struct {
			Enabled   bool          `json:"enabled"`
			Terminals []webTerminal `json:"terminals"`
		}{Enabled: enabled}
		if enabled {
			for _, t := range s.browserTerminals.List(id) {
				result.Terminals = append(result.Terminals, webTerminal{ID: t.ID, CreatedAt: t.CreatedAt, Alive: t.Alive, ExitCode: t.ExitCode})
			}
			slices.SortFunc(result.Terminals, func(a, b webTerminal) int { return a.CreatedAt.Compare(b.CreatedAt) })
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if !enabled {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "terminal inspection is disabled by this profile"})
		return
	}
	t, err := s.browserTerminals.Get(id, ref)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "terminal not found in this session"})
		return
	}
	output, truncated := t.Transcript()
	info := t.Info()
	writeJSON(w, http.StatusOK, struct {
		webTerminal
		Output    string `json:"output"`
		Truncated bool   `json:"truncated"`
		Limit     int    `json:"limit"`
	}{webTerminal{ID: info.ID, CreatedAt: info.CreatedAt, Alive: info.Alive, ExitCode: info.ExitCode}, plainTerminalOutput(output), truncated, terminal.DefaultReadCap})
}

func plainTerminalOutput(raw string) string {
	text := strings.ReplaceAll(ansi.Strip(strings.ToValidUTF8(raw, "�")), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return '\n'
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		default:
			return r
		}
	}, text)
}
