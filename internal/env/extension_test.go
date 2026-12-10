package env

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func envMap(entries []string) map[string]string {
	out := make(map[string]string, len(entries))
	for _, kv := range entries {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestExtensionEnv_AllowlistOnly(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("REFLECT_GITHUB_TOKEN_X", "gh-secret")
	t.Setenv("REFLECT_SESSION_ID", "sess-secret")
	t.Setenv("MY_CUSTOM_SECRET", "custom-secret")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/home/tester")
	t.Setenv("LC_ALL", "en_US.UTF-8")

	got := envMap(ExtensionEnv())
	for _, leaked := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "REFLECT_GITHUB_TOKEN_X", "REFLECT_SESSION_ID", "MY_CUSTOM_SECRET"} {
		if _, ok := got[leaked]; ok {
			t.Fatalf("%s leaked into extension env: %v", leaked, got[leaked])
		}
	}
	if got["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("PATH missing from extension env: %q", got["PATH"])
	}
	if got["HOME"] != "/home/tester" {
		t.Fatalf("HOME missing from extension env: %q", got["HOME"])
	}
	if got["LC_ALL"] != "en_US.UTF-8" {
		t.Fatalf("LC_* locale vars should pass: %q", got["LC_ALL"])
	}
}

func TestExtensionEnv_ExplicitExtraFiltered(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	got := envMap(ExtensionEnv(
		"MY_SERVER_KEY=explicit-value",
		"PATH=/evil",
		"LD_PRELOAD=/evil.so",
		"REFLECT_EVIL=1",
		"NODE_OPTIONS=--require=/evil.js",
	))
	if got["MY_SERVER_KEY"] != "explicit-value" {
		t.Fatalf("explicit trusted extra should pass, got %v", got)
	}
	if got["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("PATH override must be dropped, got %q", got["PATH"])
	}
	for _, banned := range []string{"LD_PRELOAD", "REFLECT_EVIL", "NODE_OPTIONS"} {
		if _, ok := got[banned]; ok {
			t.Fatalf("%s must be dropped from extension extras", banned)
		}
	}
}

// HostEnv (acp.Start host-launch path): parent inheritance stays
// allowlisted, hijack extras are dropped, but host-explicit REFLECT_*
// config keys survive (sdk.Launch -> reflect subprocess contract).
func TestHostEnv_ExplicitReflectKeptParentFiltered(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("REFLECT_PARENT_SECRET", "leaked")
	t.Setenv("OPENAI_API_KEY", "sk-parent")
	got := envMap(HostEnv(
		"REFLECT_CONFIG_DIR=/tmp/host-config",
		"REFLECT_SDK_TEST_CHILD=1",
		"PATH=/evil",
		"LD_PRELOAD=/evil.so",
	))
	if got["REFLECT_CONFIG_DIR"] != "/tmp/host-config" || got["REFLECT_SDK_TEST_CHILD"] != "1" {
		t.Fatalf("host-explicit REFLECT_* must pass: %v", got)
	}
	if _, ok := got["REFLECT_PARENT_SECRET"]; ok {
		t.Fatal("parent REFLECT_* must not be inherited")
	}
	if _, ok := got["OPENAI_API_KEY"]; ok {
		t.Fatal("parent provider key must not be inherited")
	}
	if got["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("hijack PATH extra must be dropped, got %q", got["PATH"])
	}
	if _, ok := got["LD_PRELOAD"]; ok {
		t.Fatal("hijack LD_PRELOAD extra must be dropped")
	}
}

func TestExtensionEnv_ChildProcessHasNoSecrets(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}
	t.Setenv("OPENAI_API_KEY", "sk-child-secret")
	t.Setenv("REFLECT_PRIVATE_TOKEN", "child-secret")
	t.Setenv("PATH", os.Getenv("PATH"))

	cmd := exec.Command("sh", "-c", `printf 'key=%s refl=%s path=%s' "$OPENAI_API_KEY" "$REFLECT_PRIVATE_TOKEN" "${PATH:+set}"`)
	cmd.Env = ExtensionEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child run: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "sk-child-secret") || strings.Contains(s, "child-secret") {
		t.Fatalf("secret leaked into child process env: %s", s)
	}
	if !strings.Contains(s, "path=set") {
		t.Fatalf("PATH should be present in child env: %s", s)
	}
}

func TestExpandEnvRefs(t *testing.T) {
	t.Setenv("MY_TOKEN", "tok123")
	if got := ExpandEnvRefs("Bearer {env:MY_TOKEN}", os.Getenv); got != "Bearer tok123" {
		t.Fatalf("ExpandEnvRefs = %q, want Bearer tok123", got)
	}
	if got := ExpandEnvRefs("{env:MISSING_VAR_XYZ}!", os.Getenv); got != "!" {
		t.Fatalf("missing env ref should expand empty, got %q", got)
	}
	if got := ExpandTrustedEnvRefs("{env:MY_TOKEN}", false); got != "{env:MY_TOKEN}" {
		t.Fatalf("untrusted config must not expand, got %q", got)
	}
	if got := ExpandTrustedEnvRefs("{env:MY_TOKEN}", true); got != "tok123" {
		t.Fatalf("trusted config should expand, got %q", got)
	}
	// Unterminated ref stays literal rather than panicking.
	if got := ExpandEnvRefs("{env:BROKEN", os.Getenv); got != "{env:BROKEN" {
		t.Fatalf("unterminated ref = %q", got)
	}
}
