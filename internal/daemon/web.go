package daemon

import (
	"embed"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/plugin"
)

//go:embed web/*
var browserFiles embed.FS

// BrowserBinding identifies an enabled plugin without exposing its configuration.
type BrowserBinding struct {
	Slot   string `json:"slot"`
	Plugin string `json:"plugin"`
}

// BrowserInventory includes only public plugin metadata and text contributions.
type BrowserInventory struct {
	Profile  string              `json:"profile"`
	Bindings []BrowserBinding    `json:"bindings"`
	Packages []plugin.WebPackage `json:"packages"`
}

func (s *Server) browserRoutes(pairingCode string) {
	s.relay.HandleFunc("GET /web/sessions/{id}/terminals", s.auth(s.webTerminals))
	s.relay.HandleFunc("GET /web/sessions/{id}/terminals/{terminal}", s.auth(s.webTerminals))
	s.relay.HandleFunc("GET /web/document-preview", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Enabled bool `json:"enabled"`
		}{s.browserDocument() != nil})
	}))
	previewSlots := make(chan struct{}, 2)
	s.relay.HandleFunc("POST /web/document-preview", s.auth(s.rate(func(w http.ResponseWriter, r *http.Request) {
		select {
		case previewSlots <- struct{}{}:
			defer func() { <-previewSlots }()
			s.previewDocument(w, r)
		default:
			writeJSON(w, http.StatusTooManyRequests, ErrorResponse{Error: "two previews are already loading"})
		}
	}, s.apiLimiter)))
	s.relay.HandleFunc("GET /web/sessions/{id}/activity", s.auth(s.browserSessionActivity))
	for _, route := range []string{"POST /web/sessions/{id}/reminders", "PATCH /web/sessions/{id}/reminders/{reminder}", "DELETE /web/sessions/{id}/reminders/{reminder}"} {
		s.relay.HandleFunc(route, s.auth(s.mutateBrowserReminder))
	}
	s.relay.HandleFunc("GET /web/sessions/{id}/messages/{message}/images/{image}", s.auth(s.previewChatImage))
	s.relay.HandleFunc("GET /web/image-policy", s.auth(s.browserImagePolicy))
	s.relay.HandleFunc("GET /web/plugins", s.auth(s.rate(func(w http.ResponseWriter, _ *http.Request) {
		if s.browserPlugins == nil {
			writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "plugin inventory unavailable"})
			return
		}
		data, err := s.browserPlugins()
		if err != nil {
			slog.Warn("browser plugin inventory failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "plugin inventory unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, data)
	}, s.apiLimiter)))
	s.relay.HandleFunc("POST /web/sessions/{id}/interactions/{request}", s.auth(s.answerBrowserPrompt))
	assets := map[string]string{
		"/web/document-preview.js":  "document-preview.js",
		"/web/document-preview.css": "document-preview.css",
		"/{$}":                      "index.html",
		"/web/terminal.js":          "terminal.js",
		"/web/chat.js":              "chat.js",
		"/web/chat.css":             "chat.css",
	}
	for route, name := range assets {
		s.relay.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
			http.ServeFileFS(w, r, browserFiles, "web/"+name)
		})
	}

	var mu sync.Mutex
	expires := time.Now().Add(3 * time.Minute)
	s.relay.HandleFunc("POST /web/pair", s.rate(func(w http.ResponseWriter, r *http.Request) {
		// Requiring an exact origin and a custom header prevents an unrelated
		// website from consuming the one-time code through a form submission.
		if r.Header.Get("Origin") != "http://"+r.Host {
			writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "pair from this browser window"})
			return
		}
		code, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		valid := bearer && pairingCode != "" && time.Now().Before(expires) && constantTimeEqual(code, pairingCode)
		if valid {
			pairingCode = ""
		}
		mu.Unlock()
		if !valid {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "pairing link expired or already used"})
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Key string `json:"key"`
		}{s.apiKey})
	}, s.apiLimiter))
}

func browserHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || !isLoopbackHost(host) {
			http.Error(w, "use the local browser address", http.StatusForbidden)
			return
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
