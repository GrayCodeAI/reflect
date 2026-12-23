// Package governance implements a two-level, tightest-wins permission
// ceiling modeled on POLICY ∩ PROFILE. POLICY is an administrator-controlled
// ceiling loaded from a trust-root path; PROFILE is a per-session scope that
// can only narrow the ceiling. A tool is permitted only when both layers
// allow it, so an app or agent can never loosen the enterprise ceiling.
package governance

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/permissions"
)

// DefaultProfileName is the profile applied when a session does not name one.
const DefaultProfileName = "default"

// ScopeName is a policy capability scope (e.g. "bash", "filesystem_write").
type ScopeName string

// Action is the decision for a single capability row.
type Action string

const (
	ActionAllow Action = "allow"
	ActionDeny  Action = "deny"
)

// ScopeCatalog maps every known scope to the tool families it governs. The
// evaluator is scope-name-agnostic: adding a capability is a data change in
// this catalog, never an evaluator edit. The tools of MCP servers have names
// that nobody knows in advance; ScopesForTool puts them all under "mcp".
var ScopeCatalog = map[ScopeName]string{
	"bash":              "Bash,PowerShell,Git,Jobs,Monitor,TerminalCreate,TerminalSend,RemoteRun",
	"filesystem_read":   "Read,LS,Glob,Grep,SmartRead,Outline,FuzzyFind,CodeMatch,StrReplaceEditor,RemoteRead,RemoteList",
	"filesystem_write":  "Write,Edit,StructuredEdit,MultiEdit,AtomicMultiEdit,StrReplaceEditor,NotebookEdit,Patch,Refactor,AutoImport,OrganizeImports,ResolveConflicts,EnterWorktree,ExitWorktree,Download,Screenshot,GenerateMedia,SQL,RemoteWrite",
	"filesystem_delete": "Delete",
	"network":           "WebFetch,WebSearch,Browser,Screenshot,Download,AgenticFetch,SearchX,GitHub,Forge,pr_generate,TasksToIssues,BatchExec,GenerateMedia,DependencyAudit,SQL",
	"secrets":           "CoreMemoryRead,CoreMemorySearch,RequestCredential,McpAuth",
	"spec": "Proposal,Specify,Design,Plan,Tasks,Clarify,Constitution,Analyze,Checklist,Converge,Workflow,TasksToIssues,ApproveImplementation," +
		"SpecInterview,SpecMockup,SpecAdvancePhase,SpecRestart,SpecStatus,SpecList,SpecEdit,SpecReset,SpecAdaptive,SpecAdr,SpecBdd,SpecBlast,SpecDrift,SpecGround,SpecLinks,SpecMaster,SpecParallel,SpecPlanVariations,SpecProgress,SpecProperties,SpecProvenance,SpecReview,SpecScale,SpecSuper,SpecTestFirst,SpecTestGen,SpecTrace,SpecVersion",
	"mcp":        "MCPTool,ListMcpResourcesTool,ReadMcpResourceTool,McpAuth",
	"code_intel": "CodeSearch,CodeGraph,Impact,GitHistory,LSP,MCPLSP",
}

// toolToScope reverse-indexes the catalog for evaluation.
var toolToScope = buildToolToScope()

func buildToolToScope() map[string][]ScopeName {
	m := make(map[string][]ScopeName)
	for scope, list := range ScopeCatalog {
		for _, name := range strings.Split(list, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			m[name] = append(m[name], scope)
		}
	}
	return m
}

// ScopesForTool returns the capability scopes governing a tool name.
func ScopesForTool(toolName string) []ScopeName {
	name := permissions.CanonicalToolName(toolName)
	if isMCPTool(name) {
		name = "MCPTool"
	}
	return slices.Sorted(slices.Values(toolToScope[name]))
}

func isMCPTool(name string) bool { return strings.HasPrefix(name, "mcp__") }

// Capability is a single allow/deny row in a policy document.
type Capability struct {
	Scope   ScopeName `json:"scope"`
	Action  Action    `json:"action"`
	Pattern string    `json:"pattern,omitempty"` // glob over the command, the file or the tool's name; empty = all calls
	Reason  string    `json:"reason,omitempty"`
}

// Document is the serialized form of a POLICY or PROFILE.
type Document struct {
	Version        int                    `json:"version"`
	FailClosed     bool                   `json:"fail_closed,omitempty"` // no capabilities => deny everything
	Capabilities   []Capability           `json:"capabilities"`
	DeniedTools    []string               `json:"denied_tools,omitempty"` // flat tool-name deny list
	DeniedBash     []string               `json:"denied_bash,omitempty"`  // bash command glob patterns
	SensitivePaths []string               `json:"sensitive_paths,omitempty"`
	Extra          map[string]interface{} `json:"-"`
}

// Layer is a loaded policy or profile with its parsed capabilities indexed by
// scope for fast evaluation.
type Layer struct {
	Name           string
	FailClosed     bool
	Capabilities   []Capability
	DeniedTools    map[string]struct{}
	DeniedBash     []string
	SensitivePaths []string
}

// Decision is the result of evaluating a request against the effective policy.
type Decision struct {
	Allowed bool
	Source  string // "policy" or "profile"
	Scope   ScopeName
	Rule    string
	Reason  string
}

// Engine evaluates tool requests against the composed POLICY ∩ PROFILE.
type Engine struct {
	mu      sync.RWMutex
	policy  *Layer
	profile *Layer
	// loadFailed/loadErr/loadPath record a policy file that EXISTS but
	// failed to load or parse. While set, Evaluate fails closed (deny)
	// instead of falling open to "no policy". Absent policy files never
	// set this state: no file = documented no-ceiling.
	loadFailed bool
	loadErr    error
	loadPath   string
}

// New returns an empty engine. With no policy file present the engine is
// fail-open (no ceiling — the documented unmanaged default). If LoadPolicy
// is called with a path whose file exists but fails to load/parse, the
// engine instead fails closed and denies every tool until a valid policy
// is installed via SetPolicy or a successful LoadPolicy.
func New() *Engine {
	return &Engine{}
}

// LoadPolicy loads the admin ceiling. It is a fatal configuration error to
// ship a malformed policy, so a parse failure returns an error rather than
// silently falling open:
//
//   - file absent (os.ErrNotExist): the error is returned, but the engine
//     keeps its documented no-ceiling state (absent = no policy ceiling).
//   - file present but unreadable, malformed, or an unsupported version:
//     the error is returned AND the engine enters the fail-closed state,
//     denying every Evaluate call until a valid policy is installed.
func (e *Engine) LoadPolicy(path string) error {
	layer, err := loadLayer("policy", path)
	if err != nil {
		e.mu.Lock()
		if errors.Is(err, os.ErrNotExist) {
			e.loadFailed = false
			e.loadErr = nil
			e.loadPath = ""
		} else {
			// A policy file exists (or was explicitly configured) but
			// could not be loaded: fail closed, never fall open.
			e.loadFailed = true
			e.loadErr = err
			e.loadPath = path
			e.policy = nil
		}
		e.mu.Unlock()
		return err
	}
	e.SetPolicy(layer)
	return nil
}

// PolicyLoadFailed reports whether a present-but-unloadable policy file has
// put the engine into its fail-closed deny state, along with the load error.
func (e *Engine) PolicyLoadFailed() (bool, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.loadFailed, e.loadErr
}

// Configured reports whether there is a policy to hold calls against.
func (e *Engine) Configured() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.policy != nil
}

// SetPolicy installs an in-memory policy ceiling. Exported so embedding
// hosts and tests can install a policy without touching the filesystem.
// Installing a policy (even nil, to explicitly clear one) clears any
// fail-closed load-failure state.
func (e *Engine) SetPolicy(layer *Layer) {
	e.mu.Lock()
	e.policy = layer
	e.loadFailed = false
	e.loadErr = nil
	e.loadPath = ""
	e.mu.Unlock()
}

// SetProfile replaces the session's narrow scope.
func (e *Engine) SetProfile(layer *Layer) {
	e.mu.Lock()
	e.profile = layer
	e.mu.Unlock()
}

// Profile returns the active profile layer (nil if none).
func (e *Engine) Profile() *Layer {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.profile
}

// loadLayer reads and parses a policy or profile document.
func loadLayer(name, path string) (*Layer, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is the configured trust-root policy file, not external input
	if err != nil {
		return nil, fmt.Errorf("governance: load %s: %w", name, err)
	}
	var doc Document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("governance: parse %s %s: %w", name, path, err)
	}
	return buildLayer(name, doc)
}

// BuildProfile constructs a profile layer from a document in memory.
func BuildProfile(name string, doc Document) (*Layer, error) {
	return buildLayer(name, doc)
}

// LoadLayer loads and parses a policy or profile document from disk. The name
// is used only for error messages; the layer's behavior is identical for
// policy and profile documents.
func LoadLayer(name, path string) (*Layer, error) {
	return loadLayer(name, path)
}

func buildLayer(name string, doc Document) (*Layer, error) {
	if doc.Version != 1 {
		return nil, fmt.Errorf("governance: unsupported version %d", doc.Version)
	}
	l := &Layer{
		Name:           name,
		FailClosed:     doc.FailClosed,
		Capabilities:   append([]Capability(nil), doc.Capabilities...),
		DeniedTools:    make(map[string]struct{}),
		DeniedBash:     append([]string(nil), doc.DeniedBash...),
		SensitivePaths: append([]string(nil), doc.SensitivePaths...),
	}
	// A row that can't be understood must not be skipped: it could be the one
	// that forbids something.
	for i, row := range doc.Capabilities {
		if row.Action != ActionAllow && row.Action != ActionDeny {
			return nil, fmt.Errorf("governance: capability %d: action %q is neither %q nor %q", i+1, row.Action, ActionAllow, ActionDeny)
		}
		if _, ok := ScopeCatalog[row.Scope]; !ok {
			return nil, fmt.Errorf("governance: capability %d: unknown scope %q, want one of %v", i+1, row.Scope, slices.Sorted(maps.Keys(ScopeCatalog)))
		}
	}
	for _, t := range doc.DeniedTools {
		l.DeniedTools[permissions.CanonicalToolName(t)] = struct{}{}
	}
	return l, nil
}

// Evaluate checks a tool call. A pattern matches the call if it matches one of
// texts, which say what the call does, e.g. its command or its file. The
// tightest-wins rule is: any deny in either layer denies; otherwise any allow
// permits; otherwise the request is denied when a layer is fail-closed, else
// not governed.
func (e *Engine) Evaluate(toolName string, texts ...string) Decision {
	e.mu.RLock()
	defer e.mu.RUnlock()

	// Fail-closed: a policy file was present but failed to load/parse.
	// Deny every tool rather than silently running without the ceiling
	// the administrator installed.
	if e.loadFailed {
		return Decision{
			Allowed: false,
			Source:  "policy",
			Rule:    "policy_load_failed",
			Reason:  fmt.Sprintf("governance policy present but failed to load (%s): %v", e.loadPath, e.loadErr),
		}
	}

	if e.policy == nil {
		return Decision{Allowed: true, Source: "unconfigured", Reason: "no governance policy loaded"}
	}

	// Flat deny list at the policy ceiling is absolute.
	name := permissions.CanonicalToolName(toolName)
	_, denied := e.policy.DeniedTools[name]
	if !denied && isMCPTool(name) {
		_, denied = e.policy.DeniedTools["MCPTool"]
	}
	if denied {
		return Decision{Allowed: false, Source: "policy", Rule: "denied_tools", Reason: "tool denied by policy ceiling"}
	}

	scopes := ScopesForTool(toolName)

	// POLICY layer: deny wins; allow passes the layer only when matched.
	policyDeny, policyAllow, governedByPolicy := evaluateLayer(e.policy, texts, scopes)
	if policyDeny {
		return Decision{Allowed: false, Source: "policy", Scope: policyAllow.Scope, Rule: "capability", Reason: "denied by policy ceiling"}
	}

	// PROFILE layer: may only narrow. Deny in the profile denies; allow or
	// silence does not expand beyond what the policy already permitted.
	var profileDeny bool
	var profileAllow Decision
	if e.profile != nil {
		profileDeny, profileAllow, _ = evaluateLayer(e.profile, texts, scopes)
		if profileDeny {
			return Decision{Allowed: false, Source: "profile", Scope: profileAllow.Scope, Rule: "capability", Reason: "denied by session profile"}
		}
	}

	// If the policy explicitly allowed, the profile did not deny: allow.
	if governedByPolicy && policyAllow.Allowed {
		return Decision{Allowed: true, Source: "policy", Scope: policyAllow.Scope, Rule: "capability", Reason: "allowed by policy"}
	}

	// Otherwise a fail-closed policy denies ungoverned calls; an open policy
	// leaves the decision to the normal permission pipeline.
	if e.policy.FailClosed {
		return Decision{Allowed: false, Source: "policy", Reason: "fail_closed", Rule: "not_governed"}
	}
	return Decision{Allowed: true, Source: "ungoverned", Reason: "no matching capability"}
}

// EvaluateFiles checks the files that a call names against the sensitive paths,
// which no tool may use, whatever else allows it.
func (e *Engine) EvaluateFiles(files ...string) Decision {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.policy == nil {
		return Decision{Allowed: true, Source: "unconfigured", Reason: "no governance policy loaded"}
	}
	for _, file := range files {
		// With the slash "keys/*" is also for the directory itself.
		names := []string{file, strings.TrimSuffix(file, "/") + "/"}
		for _, layer := range []*Layer{e.policy, e.profile} {
			if layer != nil && matchesAnyPattern(globMatch, layer.SensitivePaths, names...) {
				return Decision{Source: layer.Name, Rule: "sensitive_paths", Reason: "sensitive path, denied by " + layer.Name + ": " + file}
			}
		}
	}
	return Decision{Allowed: true, Source: "ungoverned", Reason: "no sensitive path"}
}

// evaluateLayer returns (denyHit, allowHit, governed). denyHit means a deny
// capability matched; allowHit carries the allow Decision when one matched.
func evaluateLayer(l *Layer, texts []string, scopes []ScopeName) (bool, Decision, bool) {
	matches := globMatch
	if slices.Contains(scopes, "bash") {
		matches = commandMatch
	}
	denyHit := false
	var allowHit Decision
	for _, cap := range l.Capabilities {
		if !slices.Contains(scopes, cap.Scope) {
			continue
		}
		if cap.Pattern != "" && !matchesAnyPattern(matches, []string{cap.Pattern}, texts...) {
			continue
		}
		if cap.Action == ActionDeny {
			denyHit = true
		} else {
			allowHit = Decision{Allowed: true, Scope: cap.Scope, Rule: "capability"}
		}
	}
	// Sensitive-path protection is a deny-only floor at every layer.
	if matchesAnyPattern(matches, l.SensitivePaths, texts...) || matchesAnyPattern(matches, l.DeniedBash, texts...) {
		denyHit = true
	}
	// A layer that names the scope with an allow grants; a layer with no
	// capability rows for the scope leaves it ungoverned unless fail-closed.
	return denyHit, allowHit, len(l.Capabilities) > 0 || len(l.DeniedTools) > 0
}

func matchesAnyPattern(matches func(pattern, text string) bool, patterns []string, texts ...string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		return slices.ContainsFunc(texts, func(text string) bool { return matches(pattern, text) })
	})
}

// commandMatch is globMatch for shell commands. A slash ends no word there, so
// "*curl*" is also for "curl https://example.com/x".
func commandMatch(pattern, command string) bool {
	slashless := strings.NewReplacer("/", "\x00")
	matched, _ := filepath.Match(slashless.Replace(pattern), slashless.Replace(command))
	return matched || globMatch(pattern, command)
}

// globMatch reports whether pattern matches subject with * wildcard and
// prefix matching for trailing *. For path patterns it also matches against
// every suffix of the subject that starts at a path separator, so a pattern
// like ".ssh/*" matches "~/.ssh/config".
func globMatch(pattern, subject string) bool {
	if pattern == "" {
		return true
	}
	if below, ok := strings.CutPrefix(pattern, "~/"); ok && globMatch(homePath()+"/"+below, subject) {
		return true
	}
	norm := strings.ReplaceAll(subject, "~", homePath())
	if matched, err := filepath.Match(pattern, norm); err == nil && matched {
		return true
	}
	if matched, err := filepath.Match(pattern, subject); err == nil && matched {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		prefix := strings.TrimSuffix(pattern, "*")
		if strings.HasPrefix(norm, prefix) || strings.HasPrefix(subject, prefix) {
			return true
		}
	}
	sep := string(filepath.Separator)
	for i := 0; i < len(subject); i++ {
		if string(subject[i]) == sep || subject[i] == '/' {
			if matched, err := filepath.Match(pattern, subject[i+1:]); err == nil && matched {
				return true
			}
		}
	}
	return false
}

func homePath() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "~"
	}
	return home
}

// defaultManagedPaths returns the platform-specific trust-root locations for
// the governance policy, mirroring the IT-managed rule locations. These are
// writable only by administrators, which is what makes the ceiling
// un-disableable from inside the agent.
//
// Absence semantics (documented no-ceiling): if no file exists at the
// managed path, installations are unmanaged and no ceiling applies. If a
// file exists but fails to load/parse, LoadPolicy puts the engine in the
// fail-closed deny state (see LoadPolicy/Evaluate) — a present-but-corrupt
// policy never falls open.
func defaultManagedPaths() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Library/Application Support/Reflect/security_policy.json"}
	default:
		return []string{"/etc/reflect/security_policy.json"}
	}
}

// ManagedPolicyPath resolves the trust-root policy file for the platform.
func ManagedPolicyPath() string {
	paths := defaultManagedPaths()
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}
