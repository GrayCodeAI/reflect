package toolsafety

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/home"
	"github.com/GrayCodeAI/reflect/internal/pathsafe"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// ──────────────────────────────────────────────────────────────────────────────
// 1. Per-tool timeout configuration
// ──────────────────────────────────────────────────────────────────────────────

// ToolTimeout returns the default timeout for a given tool name.
// Callers may still override with an explicit per-invocation value.
func ToolTimeout(toolName string) time.Duration {
	switch toolName {
	case "Bash", "bash":
		return 120 * time.Second
	case "WebFetch", "web_fetch":
		return 30 * time.Second
	case "Grep", "grep":
		return 60 * time.Second
	default:
		return 60 * time.Second
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// 2. Output size limiting
// ──────────────────────────────────────────────────────────────────────────────

const MaxOutputBytes = 500_000 // 500 KB — tune this if your tool outputs are routinely larger

// TruncateOutput trims output to MaxOutputBytes and appends an indicator.
func TruncateOutput(s string) string {
	if len(s) <= MaxOutputBytes {
		return s
	}
	// Truncate at rune boundary to avoid splitting multi-byte UTF-8 characters.
	truncated := TruncateToUTF8Boundary(s, MaxOutputBytes)
	return truncated + "\n[output truncated — showing first 500KB]"
}

// ──────────────────────────────────────────────────────────────────────────────
// 3. Destructive command detection (Bash)
// ──────────────────────────────────────────────────────────────────────────────

// destructivePatterns are additional patterns (beyond the existing
// dangerousSubstrings/suspiciousPatterns in bash.go) that the safety layer
// flags as destructive.  We purposefully keep these separate so the two lists
// are independently testable.
var destructivePatterns = []string{
	"rm -rf",
	"git reset --hard",
	"git push --force",
	"drop table",
	"> /dev/sda",
	"dd if=",
	"mkfs",
	":(){ :|:& };:",
	// find -delete and find -exec rm are rm-equivalent and must be hard-blocked
	// because they bypass the dangerousSubstrings check (no literal "rm" in the
	// command). Caught by IsDestructiveCommand so background tasks (which
	// skip the IsSuspicious permission prompt) are still blocked.
	//
	// The trailing-word form (e.g. "find -delete", "find -exec rm") below
	// matches the canonical forms. The "find ... -delete" mid-command form
	// is caught separately by findDeleteFlagRe below.
	"find -delete",
	"find -exec rm",
	"find -execdir rm",
}

// findDeleteFlagRe matches the `-delete` flag in any position of a find
// command (e.g. "find /tmp -type f -name '*.log' -delete"). The -delete
// flag is rm-equivalent and must be hard-blocked even when it appears
// mid-command.
var findDeleteFlagRe = regexp.MustCompile(`\bfind\b[^\n;&|]*-delete\b`)

// findExecRmRe matches "find ... -exec rm" / "-execdir rm" patterns with
// any number of intervening flags. The `-exec rm` form is rm-equivalent.
var findExecRmRe = regexp.MustCompile(`\bfind\b[^\n;&|]*-exec(?:dir)?\s+rm\b`)

// truncateRe matches the program that empties files and the SQL statement that
// empties tables. The word alone is part of many names, such as those of
// functions and tests.
var truncateRe = regexp.MustCompile("(?i)" + strings.Join([]string{
	`(?:^|[;&|(){}\n]|\b(?:sudo|doas|xargs|env|exec|execdir|command|nohup|time|then|do|else)\b(?:\s+-\S+)*)\s*(?:\S*/)?truncate\s`,
	`\btruncate\s+(?:-|table\b)`, `(?-i:\bTRUNCATE\b)`,
	`\b(?:psql|mysql|mariadb|sqlcmd|clickhouse|clickhouse-client|cockroach|bq|snowsql|cqlsh|duckdb)\b[^\n]*\btruncate\b`,
	`\btruncate\b[^\n]*\b(?:psql|mysql|mariadb|sqlcmd|clickhouse|clickhouse-client|cockroach|bq|snowsql|cqlsh|duckdb)\b`,
}, "|"))

// IsDestructiveCommand returns true when the command contains a pattern that
// is considered destructive.  This is a superset intended for pre-execution
// gating — it catches broader patterns than bash.go's dangerousSubstrings
// (e.g. "rm -rf ." is already caught; this also catches bare "rm -rf").
func IsDestructiveCommand(command string) bool {
	// Check full command first (catches multi-char patterns like fork bombs)
	lower := strings.ToLower(command)
	for _, pat := range destructivePatterns {
		if strings.Contains(lower, strings.ToLower(pat)) {
			return true
		}
	}
	// find -delete / find -exec rm with intervening flags (e.g.
	// "find /tmp -type f -name '*.log' -delete" or
	// "find . -name '*.tmp' -exec rm {} +")
	if findDeleteFlagRe.MatchString(command) {
		return true
	}
	if findExecRmRe.MatchString(command) || truncateRe.MatchString(command) {
		return true
	}
	// Also check each segment independently
	for _, seg := range SegmentCommand(command) {
		segLower := strings.ToLower(seg)
		for _, pat := range destructivePatterns {
			if strings.Contains(segLower, strings.ToLower(pat)) {
				return true
			}
		}
		if findDeleteFlagRe.MatchString(seg) {
			return true
		}
		if findExecRmRe.MatchString(seg) {
			return true
		}
	}
	return false
}

// ──────────────────────────────────────────────────────────────────────────────
// 4. Credential / secret detection (Write / Edit content)
// ──────────────────────────────────────────────────────────────────────────────

// credentialPatterns is a compiled set of regexes that match common secret
// formats.  All patterns are case-insensitive where appropriate.
var credentialPatterns = []*regexp.Regexp{
	// Anthropic API keys (must precede generic sk- pattern)
	regexp.MustCompile(`sk-ant-api\d{2}-[A-Za-z0-9_-]{20,}`),
	// OpenAI-style secret keys
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
	// AWS access key IDs
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	// GitHub personal access tokens (classic & fine-grained)
	regexp.MustCompile(`ghp_[A-Za-z0-9]{36,}`),
	// GitHub OAuth tokens
	regexp.MustCompile(`gho_[A-Za-z0-9]{36,}`),
	// GitLab personal access tokens
	regexp.MustCompile(`glpat-[A-Za-z0-9_-]{20,}`),
	// Slack bot/user tokens
	regexp.MustCompile(`xox[bpsar]-[A-Za-z0-9-]{10,}`),
	// Stripe secret keys (live and test)
	regexp.MustCompile(`[sr]k_(live|test)_[A-Za-z0-9]{20,}`),
	// PEM private keys
	regexp.MustCompile(`-----BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY-----`),
	// Passwords embedded in connection strings (e.g. postgres://user:pass@host/...)
	// Requires a password component (non-empty between : and @) and a host component after @.
	regexp.MustCompile(`://[^:]+:[^@\s]+@[^/\s]+`),
}

// DetectCredentials returns a non-empty description of the first credential
// pattern found in content, or "" if none match.
func DetectCredentials(content string) string {
	labels := []string{
		"Anthropic API key (sk-ant-...)",
		"OpenAI/secret key (sk-...)",
		"AWS access key (AKIA...)",
		"GitHub personal access token (ghp_...)",
		"GitHub OAuth token (gho_...)",
		"GitLab personal access token (glpat-...)",
		"Slack token (xox...)",
		"Stripe secret key",
		"PEM private key",
		"password in connection string",
	}
	for i, re := range credentialPatterns {
		if re.MatchString(content) {
			return labels[i]
		}
	}
	return ""
}

// ──────────────────────────────────────────────────────────────────────────────
// 5. Sensitive-path blocking (Read / Write / Edit)
// ──────────────────────────────────────────────────────────────────────────────

// IsSensitivePath returns a non-empty reason when path points to a file that
// should be blocked for security. The policy lives in internal/pathsafe so
// low-level packages can consult it without importing tool.
func IsSensitivePath(path string) string {
	return pathsafe.IsSensitivePath(path)
}

// commandPathSeparators splits a shell command into path-like tokens.
func commandPathSeparators(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', ';', '|', '&', '<', '>', '(', ')', '"', '\'', '`', '=':
		return true
	}
	return false
}

func expandCommandPathVariables(command string) string {
	command = strings.ReplaceAll(command, `\ `, " ")
	for _, item := range []struct {
		name  string
		value string
	}{
		{name: "HOME", value: home.MustDir()},
		{name: "REFLECT_CONFIG_DIR", value: strings.TrimSpace(env.Getenv("REFLECT_CONFIG_DIR"))},
		{name: "RELAY_CONFIG_DIR", value: strings.TrimSpace(env.Getenv("RELAY_CONFIG_DIR"))},
	} {
		if item.value == "" {
			continue
		}
		command = strings.ReplaceAll(command, "${"+item.name+"}", item.value)
		command = strings.ReplaceAll(command, "$"+item.name, item.value)
	}
	return strings.NewReplacer(`"`, "", `'`, "").Replace(command)
}

// CommandWords returns the words of a shell command as the paths that they may
// be: without quotes, and with the home directory and configured directories
// filled in.
func CommandWords(command string) []string {
	words := strings.FieldsFunc(expandCommandPathVariables(command), commandPathSeparators)
	homeDir := home.MustDir()
	for i, word := range words {
		word = strings.Trim(word, ",:")
		if below, ok := strings.CutPrefix(word, "~/"); ok && homeDir != "" {
			word = homeDir + "/" + below
		}
		words[i] = word
	}
	return slices.DeleteFunc(words, func(word string) bool { return word == "" })
}

// CommandReferencesSensitivePath returns a non-empty reason when a shell
// command string references a credential file that the file tools already
// block via IsSensitivePath (SSH keys, ~/.aws/credentials, .env, provider
// configs, …). Without this, Bash is a trivial bypass of that protection
// ("cat ~/.ssh/id_rsa"). Suffix/basename checks cover common forms, while
// IsSensitivePath keeps configured and symlinked provider paths aligned with
// the file tools.
func CommandReferencesSensitivePath(command string) string {
	// Do not try to emulate every shell parameter-expansion form here. An
	// RELAY_CONFIG_DIR reference is itself sensitive because the variable
	// identifies the credential-bearing provider-state directory. This also
	// closes modifier forms such as ${RELAY_CONFIG_DIR%/}/provider.json.
	if strings.Contains(command, "RELAY_CONFIG_DIR") {
		return "command references RELAY_CONFIG_DIR, blocked for security"
	}
	if !strings.ContainsAny(command, "/.") {
		return ""
	}
	command = expandCommandPathVariables(command)
	configuredPaths := []string{storage.ProviderConfigPath()}
	if cfgDir := strings.TrimSpace(env.Getenv("REFLECT_CONFIG_DIR")); cfgDir != "" {
		configuredPaths = append(configuredPaths, filepath.Join(cfgDir, "env"), filepath.Join(cfgDir, ".env"))
	}
	for _, candidate := range configuredPaths {
		if candidate != "" && strings.Contains(command, candidate) {
			return "command references a configured credential path, blocked for security"
		}
	}
	for _, tok := range CommandWords(command) {
		if !strings.ContainsAny(tok, "/.") {
			continue
		}
		// Keep Bash aligned with the Read/Edit/Write path policy, including a
		// provider.json rooted at RELAY_CONFIG_DIR. ResolvePath also handles
		// relative custom config directories and symlinked parents.
		if reason := IsSensitivePath(tok); reason != "" {
			return "command references a sensitive path: " + reason
		}
		for _, suffix := range pathsafe.BlockedPathSuffixes {
			if strings.HasSuffix(tok, suffix) || tok == suffix[1:] {
				return fmt.Sprintf("command references %s, blocked for security", suffix)
			}
		}
		if strings.Contains(tok, "/.ssh/") || strings.HasSuffix(tok, "/.ssh") {
			return "command references ~/.ssh, blocked for security"
		}
		if strings.HasSuffix(tok, ".reflect/provider.json") {
			return "command references provider.json, blocked for security (API credentials)"
		}
		base := tok
		if i := strings.LastIndexByte(base, '/'); i >= 0 {
			base = base[i+1:]
		}
		for _, b := range pathsafe.BlockedBasenames {
			if base == b {
				return fmt.Sprintf("command references %s, blocked for security", b)
			}
		}
		if strings.HasPrefix(base, ".env") && base != ".envrc" && !pathsafe.IsEnvTemplate(base) {
			return fmt.Sprintf("command references %s, blocked for security", base)
		}
	}
	return ""
}

// ──────────────────────────────────────────────────────────────────────────────
// 6. Symlink resolution (used by IsSensitivePath and callers)
// ──────────────────────────────────────────────────────────────────────────────

// ResolvePath returns the absolute, symlink-resolved path.
func ResolvePath(path string) (string, error) {
	return pathsafe.ResolvePath(path)
}

// ──────────────────────────────────────────────────────────────────────────────
// 7. Binary file detection (Read)
// ──────────────────────────────────────────────────────────────────────────────

const binaryProbeSize = 8192

// BinaryIndicator is the message returned instead of binary content.
const BinaryIndicator = "[binary file — not displaying]"

// IsBinaryContent returns true when data appears to be binary, detected by:
// - Null bytes in the first binaryProbeSize bytes (classic binary indicator)
// - High ratio of non-text bytes (control characters other than \n, \r, \t)
func IsBinaryContent(data []byte) bool {
	end := len(data)
	if end > binaryProbeSize {
		end = binaryProbeSize
	}
	nonText := 0
	for i := 0; i < end; i++ {
		b := data[i]
		if b == 0 {
			return true // null byte is a definitive binary indicator
		}
		// Count control characters other than common text ones (tab, newline, carriage return)
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			nonText++
		}
	}
	// If more than 30% of the probed bytes are non-text control chars, treat as binary.
	return end > 0 && float64(nonText)/float64(end) > 0.3
}

// ──────────────────────────────────────────────────────────────────────────────
// 8. SSRF protection (WebFetch / Download)
// ──────────────────────────────────────────────────────────────────────────────

// privateIPBlocks are CIDR ranges that should never be fetched by external tools.
var privateIPBlocks []*net.IPNet

func init() {
	for _, cidr := range []string{
		"127.0.0.0/8",    // loopback
		"0.0.0.0/8",      // "this network" (RFC 1122)
		"10.0.0.0/8",     // private
		"172.16.0.0/12",  // private
		"192.168.0.0/16", // private
		"169.254.0.0/16", // link-local / cloud metadata
		"100.64.0.0/10",  // CGN (RFC 6598)
		"198.18.0.0/15",  // benchmark testing (RFC 2544)
		"::1/128",        // IPv6 loopback
		"fc00::/7",       // IPv6 unique local
		"fe80::/10",      // IPv6 link-local
	} {
		_, block, _ := net.ParseCIDR(cidr)
		if block != nil {
			privateIPBlocks = append(privateIPBlocks, block)
		}
	}
}

// ssrfSkipKey is a context key that, when set, disables SSRF validation.
// Used by tests that run httptest servers on localhost.
type ssrfSkipKey struct{}

// WithSSRFSkip returns a context that skips SSRF URL validation.
func WithSSRFSkip(ctx context.Context) context.Context {
	return context.WithValue(ctx, ssrfSkipKey{}, true)
}

// ValidateURLPublic is the exported form of validateURLPublic for other
// packages that perform outbound fetches (e.g. the URL scraper). It rejects
// URLs that resolve to private/link-local ranges. The hostname is retained for
// TLS verification; callers must use SSRFSafeClient to pin the dial address.
func ValidateURLPublic(ctx context.Context, rawURL string) (validatedURL, originalHost string, err error) {
	return validateURLPublic(ctx, rawURL)
}

// SSRFSafeClient is the exported form of ssrfSafeClient for other packages.
func SSRFSafeClient(ctx context.Context, timeout time.Duration) *http.Client {
	return ssrfSafeClient(ctx, timeout)
}

// validateURLPublic rejects URLs that resolve to private/link-local IP ranges
// to prevent SSRF attacks (e.g., fetching AWS metadata at 169.254.169.254).
// Returns the validated URL and its authority, including port. SSRFSafeClient
// validates DNS again at dial time and connects to the checked IP directly.
func validateURLPublic(ctx context.Context, rawURL string) (validatedURL, originalHost string, err error) {
	if ctx.Value(ssrfSkipKey{}) != nil {
		return rawURL, "", nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", fmt.Errorf("blocked: only http/https URLs are allowed")
	}

	host := u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("blocked: URL has no host")
	}

	if _, err := publicAddresses(ctx, host, net.DefaultResolver.LookupIPAddr); err != nil {
		return "", "", err
	}
	return u.String(), u.Host, nil
}

type ipLookup func(context.Context, string) ([]net.IPAddr, error)

func publicAddresses(ctx context.Context, host string, lookup ipLookup) ([]net.IPAddr, error) {
	addrs, err := lookup(ctx, host)
	if err != nil {
		// DNS failure — block the request rather than allowing potential SSRF bypass.
		return nil, fmt.Errorf("blocked: DNS resolution failed for %q: %w", host, err)
	}
	for _, addr := range addrs {
		ip := addr.IP
		if !ip.IsGlobalUnicast() {
			return nil, fmt.Errorf("blocked: URL host %q resolves to non-public IP %s", host, ip)
		}
		// net.IPNet.Contains calls ip.To4() internally, so IPv4-mapped IPv6
		// addresses (::ffff:a.b.c.d) are correctly checked against IPv4 CIDR
		// blocks — no separate handling needed.
		for _, block := range privateIPBlocks {
			if block.Contains(ip) {
				return nil, fmt.Errorf("blocked: URL host %q resolves to private IP %s", host, ip)
			}
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("blocked: URL host %q resolved to no addresses", host)
	}
	return addrs, nil
}

type publicDialer struct {
	lookup ipLookup
	dial   func(context.Context, string, string) (net.Conn, error)
}

func (d publicDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := publicAddresses(ctx, host, d.lookup)
	if err != nil {
		return nil, err
	}
	var dialErr error
	for _, addr := range addrs {
		conn, err := d.dial(ctx, network, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		dialErr = err
	}
	return nil, dialErr
}

// ssrfSafeClient keeps URL hostnames intact for TLS/SNI and HTTP routing.
// Resolve, validate and pin at the socket boundary instead. Disable proxies so
// that proxy-side DNS cannot bypass this validation.
func ssrfSafeClient(ctx context.Context, timeout time.Duration) *http.Client {
	transport := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	transport.Proxy = nil
	transport.DialTLSContext = nil
	transport.DialTLS = nil
	if ctx.Value(ssrfSkipKey{}) == nil {
		dialer := publicDialer{lookup: net.DefaultResolver.LookupIPAddr, dial: (&net.Dialer{Timeout: timeout}).DialContext}
		transport.DialContext = dialer.DialContext
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if ctx.Value(ssrfSkipKey{}) != nil {
				return nil
			}
			_, _, err := validateURLPublic(ctx, req.URL.String())
			if err != nil {
				return err
			}
			return nil
		},
	}
}

func SegmentCommand(cmd string) []string {
	var segments []string
	var current strings.Builder
	inSingle, inDouble := false, false
	inHeredoc := false
	heredocDelim := ""
	runes := []rune(cmd)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]

		// If inside a heredoc body, consume until we find the delimiter on its own line
		if inHeredoc {
			current.WriteRune(ch)
			if ch == '\n' {
				lineStart := i + 1
				lineEnd := lineStart
				for lineEnd < len(runes) && runes[lineEnd] != '\n' {
					lineEnd++
				}
				line := strings.TrimSpace(string(runes[lineStart:lineEnd]))
				if line == heredocDelim {
					for j := lineStart; j <= lineEnd && j < len(runes); j++ {
						current.WriteRune(runes[j])
					}
					i = lineEnd
					inHeredoc = false
					heredocDelim = ""
				}
			}
			continue
		}

		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			current.WriteRune(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			current.WriteRune(ch)
			continue
		}
		if inSingle || inDouble {
			current.WriteRune(ch)
			continue
		}

		// Detect heredoc: <<EOF, << EOF, <<-EOF
		if ch == '<' && i+1 < len(runes) && runes[i+1] == '<' {
			j := i + 2
			if j < len(runes) && runes[j] == '-' {
				j++
			}
			for j < len(runes) && runes[j] == ' ' {
				j++
			}
			if j < len(runes) {
				delimStart := j
				delimQuote := rune(0)
				if runes[j] == '\'' || runes[j] == '"' {
					delimQuote = runes[j]
					j++
					delimStart = j
					for j < len(runes) && runes[j] != delimQuote {
						j++
					}
				} else {
					for j < len(runes) && runes[j] != ' ' && runes[j] != '\n' && runes[j] != '<' && runes[j] != '>' && runes[j] != '|' && runes[j] != '&' && runes[j] != ';' {
						j++
					}
				}
				if j > delimStart {
					heredocDelim = string(runes[delimStart:j])
					inHeredoc = true
					for k := i; k < j; k++ {
						current.WriteRune(runes[k])
					}
					i = j - 1
					continue
				}
			}
		}

		// Check for &&, ||
		if i+1 < len(runes) && ((ch == '&' && runes[i+1] == '&') || (ch == '|' && runes[i+1] == '|')) {
			if s := strings.TrimSpace(current.String()); s != "" {
				segments = append(segments, s)
			}
			current.Reset()
			i++ // skip second char
			continue
		}
		// Check for ; or single |
		if ch == ';' || ch == '|' {
			if s := strings.TrimSpace(current.String()); s != "" {
				segments = append(segments, s)
			}
			current.Reset()
			continue
		}
		current.WriteRune(ch)
	}
	if s := strings.TrimSpace(current.String()); s != "" {
		segments = append(segments, s)
	}
	return segments
}

// IsSuspicious returns true if the command needs a permission prompt.
// This is fail-closed: anything we can't confidently classify as safe gets flagged.
