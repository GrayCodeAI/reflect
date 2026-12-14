// Package mockup serves interactive HTML+CSS+JS spec prototypes from an
// isolated, ephemeral loopback HTTP server with SSE live reload.
//
// Security model:
//   - Always binds to 127.0.0.1:0 (separate origin from reflect web / daemon so
//     prototype JS can never access reflect web sessionStorage or API tokens).
//   - Serves strictly GET/HEAD from a validated spec mockups root directory
//     (rejects path traversal, dotfiles, and symlinks escaping root).
//   - Validates loopback Host headers to prevent DNS rebinding.
//   - Sets a prototype-safe CSP allowing self-contained HTML+CSS+JS and
//     same-origin SSE live reload without external network exfiltration.
package mockup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	reloadEndpoint = "/__reflect_reload"
	pollInterval   = 400 * time.Millisecond
	mockupCSP      = "default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'self'"
)

const reloadScriptSnippet = `<script>(function(){try{var es=new EventSource('/__reflect_reload');es.addEventListener('reload',function(){window.location.reload();});}catch(e){}})();</script>`

// ApprovalRecord records which interactive HTML mockups were approved by the
// user along with any review notes to carry into design and implementation.
type ApprovalRecord struct {
	ApprovedAt time.Time `json:"approved_at"`
	Files      []string  `json:"files"`
	Notes      string    `json:"notes,omitempty"`
}

// PreviewInfo summarizes a running mockup preview server.
type PreviewInfo struct {
	Slug     string   `json:"slug"`
	Dir      string   `json:"dir"`
	URL      string   `json:"url"`
	Files    []string `json:"files"`
	Approved bool     `json:"approved"`
}

// Server is an isolated loopback HTTP preview server for a single mockups dir.
type Server struct {
	slug     string
	root     string
	addr     string
	listener net.Listener
	httpSrv  *http.Server

	stopCh   chan struct{}
	stopOnce sync.Once

	subMu       sync.Mutex
	subscribers map[chan struct{}]struct{}
	lastFP      string
}

// Start launches a new loopback preview server rooted at dir.
func Start(slug, dir string) (*Server, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("mockup directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create mockup directory: %w", err)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve mockup directory: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		realRoot = absDir
	}

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}

	s := &Server{
		slug:        slug,
		root:        realRoot,
		addr:        ln.Addr().String(),
		listener:    ln,
		stopCh:      make(chan struct{}),
		subscribers: make(map[chan struct{}]struct{}),
		lastFP:      dirFingerprint(realRoot),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(reloadEndpoint, s.handleReload)
	mux.HandleFunc("/", s.handleFile)

	s.httpSrv = &http.Server{
		Handler:           s.wrapHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = s.httpSrv.Serve(ln)
	}()
	go s.watchLoop()

	return s, nil
}

// URL returns the base loopback URL (e.g. "http://127.0.0.1:54321/").
func (s *Server) URL() string {
	return "http://" + s.addr + "/"
}

// FileURL returns the full loopback URL for a relative mockup filename.
func (s *Server) FileURL(rel string) string {
	rel = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(rel, "\\", "/")), "/")
	if rel == "" || rel == "." {
		return s.URL()
	}
	return s.URL() + rel
}

// Root returns the canonical filesystem directory served by this server.
func (s *Server) Root() string {
	return s.root
}

// NotifyChange broadcasts a live-reload event immediately to all connected
// browser tabs viewing this preview server.
func (s *Server) NotifyChange() {
	fp := dirFingerprint(s.root)
	s.subMu.Lock()
	s.lastFP = fp
	for ch := range s.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.subMu.Unlock()
}

// Close stops the watcher and shuts down the HTTP server.
func (s *Server) Close() error {
	var err error
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.subMu.Lock()
		for ch := range s.subscribers {
			close(ch)
			delete(s.subscribers, ch)
		}
		s.subMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = s.httpSrv.Shutdown(ctx)
	})
	return err
}

func (s *Server) watchLoop() {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			fp := dirFingerprint(s.root)
			s.subMu.Lock()
			changed := fp != s.lastFP
			if changed {
				s.lastFP = fp
				for ch := range s.subscribers {
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			}
			s.subMu.Unlock()
		}
	}
}

func (s *Server) wrapHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host, s.addr) {
			http.Error(w, "loopback host required", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.ContainsRune(r.URL.Path, '\x00') || strings.Contains(r.URL.Path, "..") || strings.Contains(r.URL.RawPath, "..") {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", mockupCSP)
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(host, boundAddr string) bool {
	if host == "" {
		return false
	}
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		h = host
		port = ""
	}
	_, boundPort, _ := net.SplitHostPort(boundAddr)
	if port != "" && boundPort != "" && port != boundPort {
		return false
	}
	switch strings.ToLower(h) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	select {
	case <-s.stopCh:
		s.subMu.Unlock()
		return
	default:
		s.subscribers[ch] = struct{}{}
	}
	s.subMu.Unlock()

	defer func() {
		s.subMu.Lock()
		delete(s.subscribers, ch)
		s.subMu.Unlock()
	}()

	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh:
			return
		case _, open := <-ch:
			if !open {
				return
			}
			_, _ = w.Write([]byte("event: reload\ndata: changed\n\n"))
			flusher.Flush()
		}
	}
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Path
	if strings.ContainsRune(rawPath, '\x00') || strings.Contains(rawPath, "..") {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	cleaned := path.Clean("/" + rawPath)
	rel := strings.TrimPrefix(cleaned, "/")

	if rel == "" {
		// Serve index.html if present; otherwise render a clean flow index.
		indexPath := filepath.Join(s.root, "index.html")
		if info, err := os.Stat(indexPath); err == nil && !info.IsDir() {
			s.serveSafeFile(w, r, indexPath)
			return
		}
		s.serveIndex(w)
		return
	}

	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	candidate := filepath.Join(s.root, filepath.FromSlash(rel))
	s.serveSafeFile(w, r, candidate)
}

func (s *Server) serveSafeFile(w http.ResponseWriter, r *http.Request, candidate string) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "cannot resolve file", http.StatusForbidden)
		return
	}
	if resolved != s.root && !strings.HasPrefix(resolved, s.root+string(filepath.Separator)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	data, err := os.ReadFile(resolved) // #nosec G304 -- resolved and prefix-checked under s.root
	if err != nil {
		http.Error(w, "read failed", http.StatusInternalServerError)
		return
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	if ext == ".html" || ext == ".htm" {
		ct = "text/html; charset=utf-8"
		data = injectReloadScript(data)
	}
	w.Header().Set("Content-Type", ct)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

func (s *Server) serveIndex(w http.ResponseWriter) {
	files, _ := ListFiles(s.root)
	var b strings.Builder
	b.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>Reflect Mockups")
	if s.slug != "" {
		b.WriteString(" — " + html.EscapeString(s.slug))
	}
	b.WriteString("</title><style>body{font-family:system-ui,sans-serif;max-width:720px;margin:2rem auto;padding:0 1rem;background:#111318;color:#e6e8ec}a{color:#58c4dc;text-decoration:none}a:hover{text-decoration:underline}ul{line-height:1.8}code{color:#a9b1bd}</style></head><body>")
	b.WriteString("<h1>Interactive Mockups</h1>")
	if s.slug != "" {
		b.WriteString("<p>Spec: <code>" + html.EscapeString(s.slug) + "</code></p>")
	}
	if len(files) == 0 {
		b.WriteString("<p>No mockup files written yet. This page auto-reloads when files are added.</p>")
	} else {
		b.WriteString("<ul>")
		for _, f := range files {
			esc := html.EscapeString(f)
			fmt.Fprintf(&b, "<li><a href=\"/%s\">%s</a></li>", esc, esc)
		}
		b.WriteString("</ul>")
	}
	b.WriteString(reloadScriptSnippet)
	b.WriteString("</body></html>")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func injectReloadScript(doc []byte) []byte {
	lower := bytes.ToLower(doc)
	if idx := bytes.LastIndex(lower, []byte("</body>")); idx >= 0 {
		out := make([]byte, 0, len(doc)+len(reloadScriptSnippet))
		out = append(out, doc[:idx]...)
		out = append(out, reloadScriptSnippet...)
		out = append(out, doc[idx:]...)
		return out
	}
	return append(append([]byte(nil), doc...), reloadScriptSnippet...)
}

// ListFiles returns sorted relative paths of mockup assets in dir (excluding
// hidden files and approved.json metadata).
func ListFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if p == dir {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if name == "approved.json" {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// SaveApproval writes approved.json inside the mockups directory.
func SaveApproval(dir string, files []string, notes string) (ApprovalRecord, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ApprovalRecord{}, err
	}
	if len(files) == 0 {
		listed, err := ListFiles(dir)
		if err != nil {
			return ApprovalRecord{}, err
		}
		files = listed
	}
	rec := ApprovalRecord{
		ApprovedAt: time.Now().UTC(),
		Files:      files,
		Notes:      strings.TrimSpace(notes),
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return ApprovalRecord{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "approved.json"), data, 0o600); err != nil {
		return ApprovalRecord{}, err
	}
	return rec, nil
}

// LoadApproval reads approved.json if present. Returns (rec, true, nil) when found.
func LoadApproval(dir string) (ApprovalRecord, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "approved.json")) // #nosec G304 -- spec mockups directory validated by caller
	if err != nil {
		if os.IsNotExist(err) {
			return ApprovalRecord{}, false, nil
		}
		return ApprovalRecord{}, false, err
	}
	var rec ApprovalRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return ApprovalRecord{}, false, err
	}
	return rec, true, nil
}

func dirFingerprint(root string) string {
	var parts []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		parts = append(parts, fmt.Sprintf("%s:%d:%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// Manager tracks active isolated mockup preview servers keyed by spec slug.
type Manager struct {
	mu      sync.Mutex
	servers map[string]*Server
}

// NewManager creates an empty preview server manager.
func NewManager() *Manager {
	return &Manager{servers: make(map[string]*Server)}
}

var (
	defaultMgrOnce sync.Once
	defaultMgr     *Manager
)

// DefaultManager returns the process-wide mockup preview manager shared across
// tools, TUI slash commands, and reflect web session activity.
func DefaultManager() *Manager {
	defaultMgrOnce.Do(func() {
		defaultMgr = NewManager()
	})
	return defaultMgr
}

// Ensure returns an existing preview server for slug+dir or starts a new one.
func (m *Manager) Ensure(slug, dir string) (*Server, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	realDir := absDir
	if r, evalErr := filepath.EvalSymlinks(absDir); evalErr == nil {
		realDir = r
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.servers[slug]; ok {
		if existing.root == realDir {
			return existing, nil
		}
		_ = existing.Close()
		delete(m.servers, slug)
	}
	srv, err := Start(slug, dir)
	if err != nil {
		return nil, err
	}
	m.servers[slug] = srv
	return srv, nil
}

// Get returns the active preview server for slug, if any.
func (m *Manager) Get(slug string) (*Server, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	srv, ok := m.servers[slug]
	return srv, ok
}

// Stop closes and removes the preview server for slug.
func (m *Manager) Stop(slug string) bool {
	m.mu.Lock()
	srv, ok := m.servers[slug]
	if ok {
		delete(m.servers, slug)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	_ = srv.Close()
	return true
}

// StopAll closes every running preview server.
func (m *Manager) StopAll() {
	m.mu.Lock()
	list := make([]*Server, 0, len(m.servers))
	for k, srv := range m.servers {
		list = append(list, srv)
		delete(m.servers, k)
	}
	m.mu.Unlock()
	for _, srv := range list {
		_ = srv.Close()
	}
}

// List returns metadata for every active preview server, sorted by slug.
func (m *Manager) List() []PreviewInfo {
	m.mu.Lock()
	servers := make([]*Server, 0, len(m.servers))
	for _, srv := range m.servers {
		servers = append(servers, srv)
	}
	m.mu.Unlock()

	out := make([]PreviewInfo, 0, len(servers))
	for _, srv := range servers {
		files, _ := ListFiles(srv.root)
		_, approved, _ := LoadApproval(srv.root)
		out = append(out, PreviewInfo{
			Slug:     srv.slug,
			Dir:      srv.root,
			URL:      srv.URL(),
			Files:    files,
			Approved: approved,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}
