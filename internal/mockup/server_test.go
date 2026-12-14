package mockup

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServer_ServesHTMLWithCSPAndReloadInjection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "flow.html"), []byte("<!doctype html><html><body><h1>Demo</h1></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := Start("checkout-spec", dir)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	resp, err := http.Get(srv.FileURL("flow.html"))
	if err != nil {
		t.Fatalf("GET flow.html failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "connect-src 'self'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if !strings.Contains(string(body), "<h1>Demo</h1>") || !strings.Contains(string(body), "/__reflect_reload") {
		t.Fatalf("expected HTML with injected live-reload script, got: %s", string(body))
	}

	// Auto-index when index.html is absent.
	idxResp, err := http.Get(srv.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer idxResp.Body.Close()
	idxBody, _ := io.ReadAll(idxResp.Body)
	if !strings.Contains(string(idxBody), "flow.html") {
		t.Fatalf("expected index listing flow.html, got: %s", string(idxBody))
	}
}

func TestServer_BlocksTraversalDotfilesSymlinkEscapeAndBadHost(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "mockups")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hidden.html"), []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	srv, err := Start("sec-spec", root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	for _, tc := range []struct {
		name string
		url  string
		host string
		want int
	}{
		{"dotfile", srv.URL() + ".hidden.html", "", http.StatusForbidden},
		{"symlink escape", srv.URL() + "escape.txt", "", http.StatusForbidden},
		{"traversal", srv.URL() + "../secret.txt", "", http.StatusBadRequest},
		{"rebinding host", srv.URL(), "evil.example:80", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.host != "" {
				req.Host = tc.host
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if strings.Contains(string(body), "TOP-SECRET") {
				t.Fatalf("leaked secret outside root")
			}
			if resp.StatusCode != tc.want {
				t.Fatalf("status=%d, want %d (body=%q)", resp.StatusCode, tc.want, string(body))
			}
		})
	}
}

func TestServer_LiveReloadSSEEmitsOnChange(t *testing.T) {
	dir := t.TempDir()
	srv, err := Start("reload-spec", dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+"__reflect_reload", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	// Read initial connected comment line.
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("expected connected header, got %q err=%v", line, err)
	}
	_, _ = reader.ReadString('\n')

	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>v2</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.NotifyChange()

	gotReload := false
	for i := 0; i < 4; i++ {
		l, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE event failed: %v", err)
		}
		if strings.Contains(l, "event: reload") {
			gotReload = true
			break
		}
	}
	if !gotReload {
		t.Fatal("expected event: reload on file change")
	}
}

func TestManager_EnsureListApprovalAndStop(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>hi</h1>"), 0o600)

	mgr := NewManager()
	t.Cleanup(mgr.StopAll)

	srv1, err := mgr.Ensure("demo", dir)
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := mgr.Ensure("demo", dir)
	if err != nil {
		t.Fatal(err)
	}
	if srv1.URL() != srv2.URL() {
		t.Fatalf("expected server reuse, got %s vs %s", srv1.URL(), srv2.URL())
	}

	if _, err := SaveApproval(dir, nil, "Flows look great"); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := LoadApproval(dir)
	if err != nil || !ok || rec.Notes != "Flows look great" || len(rec.Files) != 1 {
		t.Fatalf("unexpected approval record: rec=%+v ok=%v err=%v", rec, ok, err)
	}

	listed := mgr.List()
	if len(listed) != 1 || !listed[0].Approved || listed[0].Slug != "demo" {
		t.Fatalf("unexpected manager list: %+v", listed)
	}
	if !mgr.Stop("demo") {
		t.Fatal("expected Stop to return true")
	}
	if len(mgr.List()) != 0 {
		t.Fatal("expected empty list after Stop")
	}
}
