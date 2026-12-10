package env

import (
	"os"
	"sort"
	"strings"
)

// ExtensionEnvAllowlist is the set of inherited environment variables an
// extension subprocess (MCP stdio server, plugin tool/daemon/hook, file hook,
// ACP peer) may receive from the parent process. Everything else — notably
// every REFLECT_* control variable and every provider credential in ScrubSet
// — is dropped. Values an extension legitimately needs are passed explicitly
// as extra entries (trusted config), never inherited wholesale.
//
// SSH_AUTH_SOCK is a socket path, not a credential value; it is included so
// git/ssh-backed MCP servers keep working.
var ExtensionEnvAllowlist = []string{
	"PATH",
	"HOME",
	"USER",
	"LOGNAME",
	"LANG",
	"TERM",
	"TMPDIR",
	"TEMP",
	"TMP",
	"SHELL",
	"SSH_AUTH_SOCK",
	"XDG_RUNTIME_DIR",
	// Windows process basics.
	"SystemRoot",
	"windir",
	"PATHEXT",
	"USERPROFILE",
	"HOMEDRIVE",
	"HOMEPATH",
	"APPDATA",
	"LOCALAPPDATA",
}

var extensionAllowSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ExtensionEnvAllowlist))
	for _, k := range ExtensionEnvAllowlist {
		m[strings.ToUpper(k)] = struct{}{}
	}
	return m
}()

// IsExtensionEnvAllowed reports whether an inherited variable may pass to an
// extension subprocess: allowlisted (case-insensitive) or an LC_* locale var.
func IsExtensionEnvAllowed(name string) bool {
	if strings.HasPrefix(name, "LC_") {
		return true
	}
	_, ok := extensionAllowSet[strings.ToUpper(name)]
	return ok
}

// ExtensionEnv builds the environment for an extension subprocess: the
// allowlisted slice of the parent environment plus explicit extra entries
// ("KEY=VALUE", e.g. from trusted user config for one MCP server). Extra
// entries are filtered by SanitizeEnv (hijack keys such as PATH/LD_PRELOAD
// overrides are dropped) and REFLECT_* keys are dropped so extension config
// cannot override Reflect internals; the plugin runtime adds its own
// REFLECT_PLUGIN_* variables itself after calling ExtensionEnv.
//
// Explicit extras may intentionally carry a credential for that one server
// (trusted config, possibly via {env:VAR} expansion) — inheritance from the
// parent environment is what is blocked.
func ExtensionEnv(extra ...string) []string {
	merged := make(map[string]string)
	order := make([]string, 0, 32)
	set := func(kv string) {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return
		}
		if _, dup := merged[name]; !dup {
			order = append(order, name)
		}
		merged[name] = kv
	}
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if IsExtensionEnvAllowed(name) {
			set(kv)
		}
	}
	for _, kv := range FilterExtensionExtra(extra) {
		set(kv)
	}
	sort.Strings(order)
	out := make([]string, 0, len(order))
	for _, name := range order {
		out = append(out, merged[name])
	}
	return out
}

// FilterExtensionExtra drops extra env entries that extension config must
// never set: hijack keys from SanitizeEnv (PATH, LD_PRELOAD, NODE_OPTIONS, …)
// and any REFLECT_* key.
func FilterExtensionExtra(extra []string) []string {
	sanitized := SanitizeEnv(extra)
	out := sanitized.Env[:0]
	for _, kv := range sanitized.Env {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "REFLECT_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// HostEnv builds the environment for a subprocess launched by the host
// program itself (acp.Start via sdk.WithEnv): allowlisted-only parent
// inheritance, plus the caller's explicit entries after hijack
// sanitization (PATH/LD_PRELOAD-style keys dropped). Unlike
// FilterExtensionExtra, explicit REFLECT_* keys are kept: the caller is
// the embedding host (same trust as os.Environ), and hosts legitimately
// configure a reflect subprocess with REFLECT_CONFIG_DIR/REFLECT_STATE_DIR;
// silently dropping those broke sdk.Launch. Parent REFLECT_* variables are
// still never inherited.
func HostEnv(extra ...string) []string {
	merged := make(map[string]string)
	for _, kv := range ExtensionEnv() {
		name, _, _ := strings.Cut(kv, "=")
		merged[name] = kv
	}
	for _, kv := range SanitizeEnv(extra).Env {
		name, _, _ := strings.Cut(kv, "=")
		merged[name] = kv
	}
	order := make([]string, 0, len(merged))
	for name := range merged {
		order = append(order, name)
	}
	sort.Strings(order)
	out := make([]string, 0, len(order))
	for _, name := range order {
		out = append(out, merged[name])
	}
	return out
}

// ExtensionEnvMap is ExtensionEnv for map-form explicit entries.
func ExtensionEnvMap(extra map[string]string) []string {
	if len(extra) == 0 {
		return ExtensionEnv()
	}
	entries := make([]string, 0, len(extra))
	for k, v := range extra {
		entries = append(entries, k+"="+v)
	}
	return ExtensionEnv(entries...)
}

// ExpandEnvRefs expands {env:NAME} references in value using lookup. Unknown
// names expand to the empty string. This is the Gemini-style interpolation;
// callers must only apply it to trusted config (user/global settings, CLI
// supplied config), never to project/plugin files.
func ExpandEnvRefs(value string, lookup func(string) string) string {
	if lookup == nil {
		lookup = os.Getenv
	}
	var b strings.Builder
	rest := value
	for {
		i := strings.Index(rest, "{env:")
		if i < 0 {
			b.WriteString(rest)
			break
		}
		end := strings.IndexByte(rest[i:], '}')
		if end < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		name := rest[i+len("{env:") : i+end]
		b.WriteString(lookup(name))
		rest = rest[i+end+1:]
	}
	return b.String()
}

// ExpandTrustedEnvRefs expands {env:NAME} only when trusted is true; project
// or plugin-sourced values are returned literally so an untrusted file can
// never read Reflect's process environment through config interpolation.
func ExpandTrustedEnvRefs(value string, trusted bool) string {
	if !trusted {
		return value
	}
	return ExpandEnvRefs(value, os.Getenv)
}
