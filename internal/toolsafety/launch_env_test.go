package toolsafety

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchEnvSnapshot_PrecedenceAndHTTPProxyPolicy(t *testing.T) {
	dir := t.TempDir()
	projEnv := filepath.Join(dir, "project.env")
	userEnv := filepath.Join(dir, "user.env")
	_ = os.WriteFile(projEnv, []byte("http_proxy=\"\"\nHTTP_PROXY=http://proxy.internal:8080\n"), 0o600)
	_ = os.WriteFile(userEnv, []byte("https_proxy=socks5://user:pass@127.0.0.1:1080\nCUSTOM_KEY=from-user\n"), 0o600)

	snap := NewLaunchEnvSnapshot([]LaunchEnvLayer{
		{Source: SourceProcess, Values: map[string]string{"SSH_TTY": "/dev/pts/1", "CUSTOM_KEY": "from-proc"}},
		func() LaunchEnvLayer {
			v, _ := parseDotEnvFile(projEnv)
			return LaunchEnvLayer{Source: SourceProjectEnv, Path: projEnv, Values: v}
		}(),
		func() LaunchEnvLayer {
			v, _ := parseDotEnvFile(userEnv)
			return LaunchEnvLayer{Source: SourceUserEnv, Path: userEnv, Values: v}
		}(),
	})

	if !snap.IsSSH() {
		t.Fatal("expected SSH detection from SSH_TTY")
	}
	entry, ok := snap.Get("CUSTOM_KEY")
	if !ok || entry.Value != "from-proc" || entry.Source != SourceProcess {
		t.Fatalf("expected process tier override, got %+v", entry)
	}

	proxy := ResolveHTTPProxy(snap)
	// Blank lowercase http_proxy falls back to uppercase HTTP_PROXY
	if proxy.HTTPProxy != "http://proxy.internal:8080" || proxy.HTTPOrigin != "HTTP_PROXY" {
		t.Fatalf("expected HTTP_PROXY fallback on blank lowercase, got %+v", proxy)
	}
	// Loopback always bypassed
	if !strings.Contains(proxy.NoProxy, "127.0.0.1") || !strings.Contains(proxy.NoProxy, "[::1]") {
		t.Fatalf("loopback bypass missing from NoProxy: %q", proxy.NoProxy)
	}
	// SOCKS diagnostic must NEVER leak password
	if len(proxy.Diagnostics) != 1 || proxy.Diagnostics[0].Kind != "socks" || strings.Contains(proxy.Diagnostics[0].Message, "pass") {
		t.Fatalf("unexpected proxy diagnostics: %+v", proxy.Diagnostics)
	}
}
