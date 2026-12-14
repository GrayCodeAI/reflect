package toolsafety

import (
	"bufio"
	"net/url"
	"os"
	"runtime"
	"strings"
)

// LaunchEnvSource orders environment precedence from most to least trusted.
type LaunchEnvSource string

const (
	SourceProcess    LaunchEnvSource = "process"
	SourceProjectEnv LaunchEnvSource = "project-env"
	SourceUserEnv    LaunchEnvSource = "user-env"
)

var canonicalLaunchSourceOrder = []LaunchEnvSource{SourceProcess, SourceProjectEnv, SourceUserEnv}

// LaunchEnvEntry records one resolved variable value and its source attribution.
type LaunchEnvEntry struct {
	Value  string
	Source LaunchEnvSource
	Path   string
}

// LaunchEnvLayer holds variables loaded from one source tier.
type LaunchEnvLayer struct {
	Source LaunchEnvSource
	Path   string
	Values map[string]string
}

// LaunchEnvSnapshot is an immutable snapshot of layered launch environment variables.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-launch-environment.
type LaunchEnvSnapshot struct {
	layers map[LaunchEnvSource]LaunchEnvLayer
}

func envLookupKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// NewLaunchEnvSnapshot creates an immutable multi-layer environment snapshot.
func NewLaunchEnvSnapshot(layers []LaunchEnvLayer) *LaunchEnvSnapshot {
	snap := &LaunchEnvSnapshot{
		layers: make(map[LaunchEnvSource]LaunchEnvLayer, len(layers)),
	}
	for _, layer := range layers {
		vals := make(map[string]string, len(layer.Values))
		for k, v := range layer.Values {
			vals[envLookupKey(k)] = v
		}
		snap.layers[layer.Source] = LaunchEnvLayer{
			Source: layer.Source,
			Path:   layer.Path,
			Values: vals,
		}
	}
	return snap
}

// CaptureLaunchEnv captures process env plus optional `.env` files at projectDir and userEnvPath.
func CaptureLaunchEnv(projectDotEnv, userDotEnv string) *LaunchEnvSnapshot {
	procMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			procMap[k] = v
		}
	}
	layers := []LaunchEnvLayer{{Source: SourceProcess, Values: procMap}}
	if projectDotEnv != "" {
		if vals, ok := parseDotEnvFile(projectDotEnv); ok {
			layers = append(layers, LaunchEnvLayer{Source: SourceProjectEnv, Path: projectDotEnv, Values: vals})
		}
	}
	if userDotEnv != "" {
		if vals, ok := parseDotEnvFile(userDotEnv); ok {
			layers = append(layers, LaunchEnvLayer{Source: SourceUserEnv, Path: userDotEnv, Values: vals})
		}
	}
	return NewLaunchEnvSnapshot(layers)
}

// Get returns the winning variable entry across process > project-env > user-env.
func (s *LaunchEnvSnapshot) Get(name string) (LaunchEnvEntry, bool) {
	if s == nil {
		return LaunchEnvEntry{}, false
	}
	key := envLookupKey(name)
	for _, src := range canonicalLaunchSourceOrder {
		layer, ok := s.layers[src]
		if !ok {
			continue
		}
		if val, exists := layer.Values[key]; exists {
			return LaunchEnvEntry{Value: val, Source: src, Path: layer.Path}, true
		}
	}
	return LaunchEnvEntry{}, false
}

// IsSSH reports whether SSH_CONNECTION or SSH_TTY was inherited in the process layer.
func (s *LaunchEnvSnapshot) IsSSH() bool {
	if s == nil {
		return false
	}
	proc, ok := s.layers[SourceProcess]
	if !ok {
		return false
	}
	return strings.TrimSpace(proc.Values[envLookupKey("SSH_CONNECTION")]) != "" ||
		strings.TrimSpace(proc.Values[envLookupKey("SSH_TTY")]) != ""
}

func parseDotEnvFile(path string) (map[string]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	vals := make(map[string]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" {
			vals[k] = v
		}
	}
	return vals, true
}

// LoopbackNoProxy lists loopback hosts always appended to no_proxy to protect
// local daemon/web UI traffic from proxy routing loops.
var LoopbackNoProxy = []string{"localhost", "127.0.0.1", "::1", "[::1]"}

// ProxyDiagnostic reports why an env proxy candidate was rejected (credential-free).
type ProxyDiagnostic struct {
	Kind    string `json:"kind"` // "socks" | "invalid"
	Origin  string `json:"origin"`
	Message string `json:"message"`
}

// HTTPProxyResolution holds the resolved outbound HTTP(S) proxy policy and diagnostics.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-http-proxy.
type HTTPProxyResolution struct {
	HTTPProxy   string            `json:"http_proxy,omitempty"`
	HTTPOrigin  string            `json:"http_origin,omitempty"`
	HTTPSProxy  string            `json:"https_proxy,omitempty"`
	HTTPSOrigin string            `json:"https_origin,omitempty"`
	NoProxy     string            `json:"no_proxy"`
	Diagnostics []ProxyDiagnostic `json:"diagnostics,omitempty"`
}

// ResolveHTTPProxy resolves http_proxy/https_proxy/no_proxy lowercase-first,
// skips blank values, merges loopback bypass entries, and flags invalid/SOCKS URLs
// without exposing credentials in diagnostics.
func ResolveHTTPProxy(env *LaunchEnvSnapshot) HTTPProxyResolution {
	res := HTTPProxyResolution{}
	if httpVal, httpVar, ok := readEnvPair(env, "http_proxy"); ok {
		if validURL, diag := validateProxyURL(httpVal, httpVar); diag != nil {
			res.Diagnostics = append(res.Diagnostics, *diag)
		} else {
			res.HTTPProxy = validURL
			res.HTTPOrigin = httpVar
		}
	}
	if httpsVal, httpsVar, ok := readEnvPair(env, "https_proxy"); ok {
		if validURL, diag := validateProxyURL(httpsVal, httpsVar); diag != nil {
			res.Diagnostics = append(res.Diagnostics, *diag)
		} else {
			res.HTTPSProxy = validURL
			res.HTTPSOrigin = httpsVar
		}
	}
	if allVal, allVar, ok := readEnvPair(env, "all_proxy"); ok && (res.HTTPProxy == "" || res.HTTPSProxy == "") {
		if validURL, diag := validateProxyURL(allVal, allVar); diag != nil {
			res.Diagnostics = append(res.Diagnostics, *diag)
		} else {
			if res.HTTPProxy == "" {
				res.HTTPProxy = validURL
				res.HTTPOrigin = allVar
			}
			if res.HTTPSProxy == "" {
				res.HTTPSProxy = validURL
				res.HTTPSOrigin = allVar
			}
		}
	}

	var bypass []string
	if noProxyVal, _, ok := readEnvPair(env, "no_proxy"); ok {
		for _, item := range strings.Split(noProxyVal, ",") {
			if t := strings.TrimSpace(item); t != "" {
				bypass = append(bypass, t)
			}
		}
	}
	seen := make(map[string]bool, len(bypass)+len(LoopbackNoProxy))
	for _, b := range bypass {
		seen[strings.ToLower(b)] = true
	}
	for _, lb := range LoopbackNoProxy {
		if !seen[lb] {
			bypass = append(bypass, lb)
			seen[lb] = true
		}
	}
	res.NoProxy = strings.Join(bypass, ",")
	return res
}

func readEnvPair(env *LaunchEnvSnapshot, lower string) (val, name string, ok bool) {
	if env == nil {
		return "", "", false
	}
	for _, cand := range []string{lower, strings.ToUpper(lower)} {
		if e, exists := env.Get(cand); exists && strings.TrimSpace(e.Value) != "" {
			return strings.TrimSpace(e.Value), cand, true
		}
	}
	return "", "", false
}

func validateProxyURL(raw, origin string) (string, *ProxyDiagnostic) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", &ProxyDiagnostic{
			Kind:    "invalid",
			Origin:  origin,
			Message: origin + " is not a valid http:// or https:// proxy URL",
		}
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "http" || scheme == "https":
		return u.String(), nil
	case strings.HasPrefix(scheme, "socks"):
		return "", &ProxyDiagnostic{
			Kind:    "socks",
			Origin:  origin,
			Message: origin + " specifies a SOCKS proxy scheme; only http/https proxies are supported directly",
		}
	default:
		return "", &ProxyDiagnostic{
			Kind:    "invalid",
			Origin:  origin,
			Message: origin + " uses unsupported scheme " + scheme + ": (want http or https)",
		}
	}
}
