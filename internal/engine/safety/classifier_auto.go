package safety

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// P1-1 classifier auto-approve (env-gated, default OFF). This file is the
// policy core: it defines the AutoClassifier seam the host wires to Relay,
// the fail-closed decision stage that runs after the deterministic
// classifiers, dangerous-pattern gating, the loop guard, and the classifier
// audit log. Reflect owns this policy; the model call itself belongs to
// Relay behind the seam (see internal/engine relayAutoClassifier).

// ClassifierAutoEnvVar is the environment gate the host composition root
// requires in addition to the classifier_auto setting before wiring the
// Relay-backed seam. Both must be present; either alone stays disabled.
const ClassifierAutoEnvVar = "REFLECT_CLASSIFIER_AUTO"

// ClassifierAutoEnvEnabled reports whether the env gate is open. A nil
// getenv uses os.Getenv.
func ClassifierAutoEnvEnabled(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.TrimSpace(getenv(ClassifierAutoEnvVar)) == "1"
}

// DefaultClassifierTimeout bounds one classifier consultation. A seam that
// exceeds it (or returns an error / unparseable verdict) is denied
// fail-closed; the decision never waits on a hung model call.
const DefaultClassifierTimeout = 10 * time.Second

// ClassifierLoopGuardLimit is the number of consecutive classifier denials
// (explicit deny, error, timeout, or unparseable verdict) after which the
// engine stops consulting the classifier for the rest of the session and
// surfaces subsequent calls to the user prompt (interactive) or denies them
// (unattended). Reset via ResetClassifierLoopGuard or a new session.
const ClassifierLoopGuardLimit = 3

// Decision reasons for classifier-stage outcomes.
const (
	ReasonClassifierApproved         DecisionReason = "classifier_approved"
	ReasonClassifierDenied           DecisionReason = "classifier_denied"
	ReasonClassifierUnavailable      DecisionReason = "classifier_unavailable"
	ReasonClassifierDangerousBlocked DecisionReason = "classifier_dangerous_blocked"
	ReasonClassifierLoopGuard        DecisionReason = "classifier_loop_guard"
)

// ClassifierVerdict is the normalized classifier outcome.
type ClassifierVerdict string

const (
	VerdictApprove ClassifierVerdict = "approve"
	VerdictDeny    ClassifierVerdict = "deny"
	VerdictUnknown ClassifierVerdict = "unknown"
)

// maxClassifierAction is the longest action the classifier decides about. It
// can't judge what it doesn't see, so longer ones are handled as without it.
const maxClassifierAction = 16 << 10

// ClassifierRequest describes one tool call to the seam. Summary is all that
// the call is about to do, see ActionText; ArgsHash is a correlation hash for
// audit, not sent to the model by the Relay adapter.
type ClassifierRequest struct {
	Tool          string
	Summary       string
	Identity      string
	ArgsHash      string
	Deterministic string // deterministic classifier label: safe/unsafe/unknown
}

// ClassifierResponse is the seam result. ModelID is the model id returned
// by the runtime (Relay route) for audit; empty when unknown.
type ClassifierResponse struct {
	Verdict ClassifierVerdict
	ModelID string
}

// AutoClassifier is the seam between Reflect policy and the Relay-backed
// model call. The host wires a Relay adapter (internal/engine) when
// classifier_auto is enabled; nil means disabled (deterministic path only).
// Implementations must honour ctx cancellation.
type AutoClassifier interface {
	Classify(ctx context.Context, req ClassifierRequest) (ClassifierResponse, error)
}

// ParseClassifierVerdict strictly parses a model response into a verdict.
// Accepted forms: a JSON object {"verdict": "..."} (or "decision"), or text
// whose first alphabetic token is approve/approved/allow/allowed or
// deny/denied/block/blocked. Anything else is VerdictUnknown, which the
// policy stage denies fail-closed.
func ParseClassifierVerdict(raw string) ClassifierVerdict {
	s := strings.TrimSpace(raw)
	if s == "" {
		return VerdictUnknown
	}
	if strings.HasPrefix(s, "{") {
		var obj struct {
			Verdict  string `json:"verdict"`
			Decision string `json:"decision"`
		}
		if err := json.Unmarshal([]byte(s), &obj); err == nil {
			v := strings.TrimSpace(obj.Verdict)
			if v == "" {
				v = strings.TrimSpace(obj.Decision)
			}
			if v != "" {
				return verdictFromToken(v)
			}
		}
	}
	s = strings.Trim(s, "` \t\r\n")
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z')
	})
	if len(fields) == 0 {
		return VerdictUnknown
	}
	return verdictFromToken(fields[0])
}

func verdictFromToken(v string) ClassifierVerdict {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "approve", "approved", "allow", "allowed":
		return VerdictApprove
	case "deny", "denied", "block", "blocked":
		return VerdictDeny
	default:
		return VerdictUnknown
	}
}

// ClassifierArgsHash hashes tool+args for audit correlation without storing
// raw arguments (which may contain secrets) in the audit log.
func ClassifierArgsHash(toolName string, args map[string]interface{}) string {
	data, err := json.Marshal(args)
	if err != nil {
		data = []byte{}
	}
	sum := sha256.Sum256(append([]byte(canonicalToolName(toolName)+"\x00"), data...))
	return hex.EncodeToString(sum[:])
}

// Supplementary dangerous patterns beyond tool.IsDestructiveCommand. These
// require an explicit classifier_auto_allow_dangerous entry before the
// classifier may approve them; the classifier alone can never approve them.
var classifierDangerousRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bgit\s+push\b[^;&|\n]*(--force\b|--force-with-lease\b|\s-f\b)`),
	regexp.MustCompile(`(?i)\brm\s+(-[a-z]*r|--recursive)\b`),
	regexp.MustCompile(`(?i)\b(terraform|pulumi)\s+apply\b`),
	regexp.MustCompile(`(?i)\bkubectl\s+(apply|replace)\b`),
	regexp.MustCompile(`(?i)\bdeploy\w*\b[^;\n|&]*\b(prod|production)\b`),
	regexp.MustCompile(`(?i)\b(prod|production)\b[^;\n|&]*\bdeploy\w*`),
	regexp.MustCompile(`(?i)\bvercel\b[^;\n|&]*--prod\b`),
	regexp.MustCompile(`(?i)\b(wrangler|fly)\s+deploy\b`),
}

// IsClassifierDangerousCommand reports whether a shell command matches the
// existing destructive-command list or the supplementary classifier-dangerous
// patterns (force-push variants, recursive rm without -f, prod deploys).
func IsClassifierDangerousCommand(command string) bool {
	if tool.IsDestructiveCommand(command) {
		return true
	}
	for _, re := range classifierDangerousRes {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

// isClassifierDangerous reports classifier-dangerous status for a tool call,
// preferring the full command argument over the truncated summary.
func (pe *PermissionEngine) isClassifierDangerous(toolName string, tc ToolCallInfo, summary string) bool {
	canon := canonicalToolName(toolName)
	if canon != "Bash" && canon != "PowerShell" {
		return false
	}
	cmd, ok := tc.Args["command"].(string)
	if !ok || strings.TrimSpace(cmd) == "" {
		cmd = summary
	}
	if IsClassifierDangerousCommand(cmd) {
		return true
	}
	return canon == "PowerShell" && tool.IsPowerShellDestructive(cmd)
}

// classifierDangerousAllowed reports whether an explicit
// classifier_auto_allow_dangerous spec matches this call. Specs use the
// same Tool(pattern) / Tool:pattern rule form as NeverAllow; a tool-wide
// spec with an empty pattern does not count (too broad for dangerous calls).
func (pe *PermissionEngine) classifierDangerousAllowed(toolName, identity string) bool {
	if pe == nil || len(pe.ClassifierAllowDangerous) == 0 {
		return false
	}
	canon := canonicalToolName(toolName)
	var patterns []string
	for _, spec := range pe.ClassifierAllowDangerous {
		toolPart, pattern := parseRuleSpec(spec)
		if strings.TrimSpace(pattern) == "" {
			continue
		}
		if toolPart != "*" && canonicalToolName(toolPart) != canon {
			continue
		}
		patterns = append(patterns, pattern)
	}
	return permissions.AllowRulesMatch(canon, patterns, identity)
}

// classifierDeterministicLabel renders the first-stage deterministic verdict
// for the classifier request: Bash via permissions.Classifier, writes via
// the file-write classifier result already computed by the caller.
func (pe *PermissionEngine) classifierDeterministicLabel(toolName, identity string, isSafe bool) string {
	switch canonicalToolName(toolName) {
	case "Bash":
		if pe != nil && pe.Classifier != nil {
			return pe.Classifier.Classify(identity)
		}
		return "unknown"
	case "Write", "Edit", "StructuredEdit", "MultiEdit", "FileEdit", "NotebookEdit":
		if isSafe {
			return "safe"
		}
		return "unsafe"
	default:
		if isSafe {
			return "safe"
		}
		return "unknown"
	}
}

// classifierUnattendedCtxKey carries the host-threaded unattended marker.
type classifierUnattendedCtxKey struct{}

// WithClassifierUnattended marks ctx as an unattended (cron/CI/daemon/exec)
// context. Hosts that cannot set PermissionEngine.Unattended at configure
// time thread this through CheckTool contexts instead.
func WithClassifierUnattended(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, classifierUnattendedCtxKey{}, true)
}

func classifierCtxUnattended(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(classifierUnattendedCtxKey{}).(bool)
	return v
}

var classifierUnattendedEnvVars = []string{
	"GITHUB_ACTIONS", "GITLAB_CI", "CIRCLECI", "JENKINS_URL", "BUILDKITE",
	"TEAMCITY_VERSION", "TF_BUILD", "DRONE",
}

// envIndicatesUnattended detects cron/CI environments from well-known
// variables. A nil getenv uses os.Getenv.
func envIndicatesUnattended(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	if v := strings.TrimSpace(getenv("REFLECT_CLASSIFIER_UNATTENDED")); v == "1" || strings.EqualFold(v, "true") {
		return true
	}
	for _, name := range classifierUnattendedEnvVars {
		if strings.TrimSpace(getenv(name)) != "" {
			return true
		}
	}
	if ci := strings.TrimSpace(getenv("CI")); ci != "" && !strings.EqualFold(ci, "false") && ci != "0" && !strings.EqualFold(ci, "no") {
		return true
	}
	return false
}

// isClassifierUnattended resolves unattended status: explicit engine flag
// (exec/daemon wiring), context marker, no prompt callback (headless), or
// CI/cron environment. Only consulted when classifier auto is enabled.
func (pe *PermissionEngine) isClassifierUnattended(ctx context.Context) bool {
	if pe != nil && pe.Unattended {
		return true
	}
	if classifierCtxUnattended(ctx) {
		return true
	}
	if pe != nil && pe.PromptFn == nil {
		return true
	}
	return envIndicatesUnattended(nil)
}

func (pe *PermissionEngine) classifierTimeout() time.Duration {
	if pe != nil && pe.ClassifierTimeout > 0 {
		return pe.ClassifierTimeout
	}
	return DefaultClassifierTimeout
}

// classifierLoopGuard tracks consecutive classifier denials. Tripped state
// is session-scoped and shared across engine clones (like Metrics/audit).
type classifierLoopGuard struct {
	mu          sync.Mutex
	consecutive int
	tripped     bool
}

func (g *classifierLoopGuard) recordDenial() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.consecutive++
	if g.consecutive >= ClassifierLoopGuardLimit {
		g.tripped = true
	}
}

func (g *classifierLoopGuard) recordApproval() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.consecutive = 0
}

func (g *classifierLoopGuard) isTripped() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tripped
}

func (g *classifierLoopGuard) reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.consecutive = 0
	g.tripped = false
}

// ClassifierLoopGuardTripped reports whether the loop guard has tripped.
func (pe *PermissionEngine) ClassifierLoopGuardTripped() bool {
	if pe == nil {
		return false
	}
	return pe.classifierGuard.isTripped()
}

// ResetClassifierLoopGuard clears consecutive denials and the tripped flag.
// Hosts call this when the user explicitly resumes after a guard surface.
func (pe *PermissionEngine) ResetClassifierLoopGuard() {
	if pe == nil {
		return
	}
	pe.classifierGuard.reset()
}

// ClassifierAuditEntry records one classifier-stage decision. ArgsHash is a
// SHA-256 correlation hash; raw arguments are never stored here.
type ClassifierAuditEntry struct {
	Time     time.Time      `json:"time"`
	Tool     string         `json:"tool"`
	ArgsHash string         `json:"args_hash"`
	Verdict  string         `json:"verdict"`
	ModelID  string         `json:"model_id,omitempty"`
	Latency  time.Duration  `json:"latency_ns"`
	Reason   DecisionReason `json:"reason"`
}

// classifierAuditLog is a fixed-size ring buffer of classifier decisions,
// mirroring permissionAuditLog. Shared across engine clones.
type classifierAuditLog struct {
	mu      sync.Mutex
	entries []ClassifierAuditEntry
	head    int
	full    bool
}

func newClassifierAuditLog(capacity int) *classifierAuditLog {
	if capacity <= 0 {
		capacity = 256
	}
	return &classifierAuditLog{entries: make([]ClassifierAuditEntry, capacity)}
}

func (l *classifierAuditLog) record(e ClassifierAuditEntry) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries[l.head] = e
	l.head++
	if l.head >= len(l.entries) {
		l.head = 0
		l.full = true
	}
}

// Recent returns the most recent n entries in chronological order.
func (l *classifierAuditLog) Recent(n int) []ClassifierAuditEntry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	size := len(l.entries)
	if !l.full {
		size = l.head
	}
	if n <= 0 || n > size {
		n = size
	}
	out := make([]ClassifierAuditEntry, 0, n)
	start := l.head - n
	if start < 0 {
		start += len(l.entries)
	}
	for i := 0; i < n; i++ {
		out = append(out, l.entries[(start+i)%len(l.entries)])
	}
	return out
}

// Format returns a human-readable classifier audit trail for display,
// mirroring permissionAuditLog.Format. Entries carry the SHA-256 args hash
// only — raw tool arguments are never stored on an entry, so they can
// never appear here.
func (l *classifierAuditLog) Format(n int) string {
	if l == nil {
		return "No classifier decisions recorded yet."
	}
	entries := l.Recent(n)
	if len(entries) == 0 {
		return "No classifier decisions recorded yet."
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Classifier Audit (last %d):\n", len(entries)))
	for _, e := range entries {
		model := e.ModelID
		if model == "" {
			model = "-"
		}
		b.WriteString(fmt.Sprintf("  [%s] %s verdict=%s reason=%s model=%s latency=%s args_sha256=%s\n",
			e.Time.Format("15:04:05"), e.Tool, e.Verdict, e.Reason, model, e.Latency, e.ArgsHash))
	}
	return b.String()
}

// ClassifierAuditRecent returns recent classifier audit entries (oldest
// first), or nil when no classifier audit log is attached.
func (pe *PermissionEngine) ClassifierAuditRecent(n int) []ClassifierAuditEntry {
	if pe == nil || pe.classifierAudit == nil {
		return nil
	}
	return pe.classifierAudit.Recent(n)
}

// ClassifierDecisionHookFunc receives every classifier-stage audit
// entry beside the in-memory ring (see classifierDecision). It mirrors
// ApprovalHook: hosts install it to persist decisions (the engine
// package forwards to the tamper-evident security log). Entries carry
// the SHA-256 args hash only — raw arguments never reach the hook. The
// hook must be fail-open; a panic is recovered in notifyClassifierDecision
// so a broken sink can never change a permission decision.
type ClassifierDecisionHookFunc func(entry ClassifierAuditEntry)

// notifyClassifierDecision invokes OnClassifierDecision (when set) with
// panic recovery: persistence is observability, never a decision input.
func (pe *PermissionEngine) notifyClassifierDecision(entry ClassifierAuditEntry) {
	hook := pe.OnClassifierDecision
	if hook == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("classifier decision hook panicked; decision unaffected", "panic", r)
		}
	}()
	hook(entry)
}

// classifierDecision is the auto stage. Returns handled=false to fall
// through to the existing prompt path (disabled, preview evaluation,
// interactive seam-unavailable, or loop-guard surface). Fail-closed: every
// consulted non-approve outcome is a Deny and counts toward the loop guard.
func (pe *PermissionEngine) classifierDecision(ctx context.Context, tc ToolCallInfo, summary, deterministic string, dangerous, execution bool) (Decision, bool) {
	if pe == nil || !pe.ClassifierAuto || !execution {
		return Decision{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	argsHash := ClassifierArgsHash(tc.Name, tc.Args)
	unattended := pe.isClassifierUnattended(ctx)
	audit := func(verdict, modelID string, latency time.Duration, reason DecisionReason) {
		entry := ClassifierAuditEntry{
			Time: time.Now(), Tool: tc.Name, ArgsHash: argsHash, Verdict: verdict,
			ModelID: modelID, Latency: latency, Reason: reason,
		}
		if pe.classifierAudit != nil {
			pe.classifierAudit.record(entry)
		}
		pe.notifyClassifierDecision(entry)
	}
	// Dangerous patterns need an explicit config allowlist entry; the
	// classifier alone can never approve them. Do not spend a model call.
	if dangerous && !pe.classifierDangerousAllowed(tc.Name, ToolIdentity(tc.Name, tc.Args)) {
		audit("deny", "", 0, ReasonClassifierDangerousBlocked)
		return Decision{
			Outcome: DecisionDeny, Reason: ReasonClassifierDangerousBlocked,
			Message: "denied: dangerous pattern requires explicit classifier_auto_allow_dangerous config; classifier cannot approve it alone",
		}, true
	}
	// Loop guard: stop asking the classifier after repeated denials.
	if pe.classifierGuard.isTripped() {
		audit("loop_guard", "", 0, ReasonClassifierLoopGuard)
		if unattended {
			return Decision{
				Outcome: DecisionDeny, Reason: ReasonClassifierLoopGuard,
				Message: "denied: classifier loop guard tripped after repeated denials; start a new session to reset",
			}, true
		}
		return Decision{}, false // surface to the user prompt
	}
	seam := pe.AutoClassifier
	action := ActionText(tc.Name, tc.Args)
	if seam == nil || len(action) > maxClassifierAction {
		audit("unavailable", "", 0, ReasonClassifierUnavailable)
		if unattended {
			return Decision{
				Outcome: DecisionDeny, Reason: ReasonClassifierUnavailable,
				Message: "denied: classifier auto-approve is unavailable in an unattended context (fail-closed)",
			}, true
		}
		return Decision{}, false // degrade to the human prompt
	}

	cctx, cancel := context.WithTimeout(ctx, pe.classifierTimeout())
	defer cancel()
	start := time.Now()
	type result struct {
		resp ClassifierResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := seam.Classify(cctx, ClassifierRequest{
			Tool: tc.Name, Summary: action, Identity: ToolIdentity(tc.Name, tc.Args),
			ArgsHash: argsHash, Deterministic: deterministic,
		})
		ch <- result{resp: resp, err: err}
	}()
	select {
	case <-cctx.Done():
		audit("timeout", "", time.Since(start), ReasonClassifierUnavailable)
		pe.classifierGuard.recordDenial()
		return Decision{
			Outcome: DecisionDeny, Reason: ReasonClassifierUnavailable,
			Message: "denied: classifier timed out or was cancelled (fail-closed)",
		}, true
	case out := <-ch:
		latency := time.Since(start)
		if out.err != nil {
			audit("error", out.resp.ModelID, latency, ReasonClassifierUnavailable)
			pe.classifierGuard.recordDenial()
			return Decision{
				Outcome: DecisionDeny, Reason: ReasonClassifierUnavailable,
				Message: "denied: classifier error (fail-closed): " + truncateRunes(out.err.Error(), 200),
			}, true
		}
		switch out.resp.Verdict {
		case VerdictApprove:
			audit("approve", out.resp.ModelID, latency, ReasonClassifierApproved)
			pe.classifierGuard.recordApproval()
			msg := "approved by classifier auto-approve"
			if strings.TrimSpace(out.resp.ModelID) != "" {
				msg += " (model " + out.resp.ModelID + ")"
			}
			return Decision{Outcome: DecisionAllow, Reason: ReasonClassifierApproved, Message: msg}, true
		case VerdictDeny:
			audit("deny", out.resp.ModelID, latency, ReasonClassifierDenied)
			pe.classifierGuard.recordDenial()
			msg := "denied by classifier auto-approve"
			if strings.TrimSpace(out.resp.ModelID) != "" {
				msg += " (model " + out.resp.ModelID + ")"
			}
			return Decision{Outcome: DecisionDeny, Reason: ReasonClassifierDenied, Message: msg}, true
		default:
			audit("unknown", out.resp.ModelID, latency, ReasonClassifierUnavailable)
			pe.classifierGuard.recordDenial()
			return Decision{
				Outcome: DecisionDeny, Reason: ReasonClassifierUnavailable,
				Message: "denied: classifier returned an unparseable verdict (fail-closed)",
			}, true
		}
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
