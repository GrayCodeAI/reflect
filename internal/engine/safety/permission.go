package safety

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	contracts "github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

var permissionANSIRe = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\))`)

// PermissionRequest is sent from engine to TUI when a tool needs approval.
type PermissionRequest struct {
	contracts.PermissionRequest
	Context context.Context `json:"-"`
	// Args is the call's input as the model gave it. Hosts must redact it
	// before showing it.
	Args     map[string]any `json:"-"`
	Response chan bool
}

// PermissionMemory stores always-allow and always-deny rules.
//
// It is a legacy (frozen) store after P0-1: the permission engine migrates
// its grants once into the primary RememberedRules store and then consults
// only that store. PermissionMemory remains the writable session facade —
// every mutation also mirrors into the attached primary store (see
// AttachMirror) so existing callers that write session rules here keep
// working without the engine consulting this store directly.
type PermissionMemory struct {
	mu         sync.RWMutex
	allowRules []string // patterns like "bash:go test*", "file_write:*.go"
	denyRules  []string
	allowAll   map[string]bool // tool names that are always allowed
	allowExact map[string]bool // literal tool+identity grants
	denyExact  map[string]bool // literal tool+identity denials
	// mirror, when set, receives every mutation as a RememberedRule. It is
	// guarded by mu.
	mirror *permissions.RememberedRules
}

// AttachMirror points this memory at the primary rule store so subsequent
// mutations write through to it. The engine attaches its Rules store at
// construction and on every migration/sync boundary.
func (pm *PermissionMemory) AttachMirror(r *permissions.RememberedRules) {
	if pm == nil {
		return
	}
	pm.mu.Lock()
	pm.mirror = r
	pm.mu.Unlock()
}

// mirrorAddLocked mirrors one grant into the primary store. Callers must
// hold pm.mu (write lock).
func (pm *PermissionMemory) mirrorAddLocked(g permissions.Grant) {
	if pm.mirror == nil {
		return
	}
	pm.mirror.Add(permissions.RememberedRuleFromGrant(g, permissions.ScopeSession))
}

// mirrorRemoveLocked removes one previously mirrored grant. Callers must
// hold pm.mu (write lock).
func (pm *PermissionMemory) mirrorRemoveLocked(g permissions.Grant) {
	if pm.mirror == nil {
		return
	}
	pm.mirror.RemoveRule(permissions.RememberedRuleFromGrant(g, permissions.ScopeSession))
}

// RuleSnapshot is an immutable copy of remembered permission rules.
type RuleSnapshot struct {
	AllowRules []string
	DenyRules  []string
	AllowAll   map[string]bool
	AllowExact map[string]bool
	DenyExact  map[string]bool
}

func NewPermissionMemory() *PermissionMemory {
	return &PermissionMemory{allowAll: make(map[string]bool), allowExact: make(map[string]bool), denyExact: make(map[string]bool)}
}

// Snapshot returns a deep copy that can safely be used by one evaluation.
func (pm *PermissionMemory) Snapshot() RuleSnapshot {
	if pm == nil {
		return RuleSnapshot{AllowAll: map[string]bool{}}
	}
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	allowAll := make(map[string]bool, len(pm.allowAll))
	for name, allowed := range pm.allowAll {
		allowAll[name] = allowed
	}
	allowExact := make(map[string]bool, len(pm.allowExact))
	for key, allowed := range pm.allowExact {
		allowExact[key] = allowed
	}
	denyExact := make(map[string]bool, len(pm.denyExact))
	for key, denied := range pm.denyExact {
		denyExact[key] = denied
	}
	return RuleSnapshot{AllowRules: append([]string(nil), pm.allowRules...), DenyRules: append([]string(nil), pm.denyRules...), AllowAll: allowAll, AllowExact: allowExact, DenyExact: denyExact}
}

// NewPermissionMemoryFromSnapshot creates an independent rule store.
func NewPermissionMemoryFromSnapshot(snapshot RuleSnapshot) *PermissionMemory {
	allowAll := make(map[string]bool, len(snapshot.AllowAll))
	for name, allowed := range snapshot.AllowAll {
		allowAll[name] = allowed
	}
	allowExact := make(map[string]bool, len(snapshot.AllowExact))
	for key, allowed := range snapshot.AllowExact {
		allowExact[key] = allowed
	}
	denyExact := make(map[string]bool, len(snapshot.DenyExact))
	for key, denied := range snapshot.DenyExact {
		denyExact[key] = denied
	}
	return &PermissionMemory{allowRules: append([]string(nil), snapshot.AllowRules...), denyRules: append([]string(nil), snapshot.DenyRules...), allowAll: allowAll, allowExact: allowExact, denyExact: denyExact}
}

// ensureMapsLocked keeps PermissionMemory's exported zero value usable. The
// constructor initializes these maps for the common path, but replacement
// engines and integrations may intentionally use var pm PermissionMemory.
// Callers must hold pm.mu while invoking this helper.
func (pm *PermissionMemory) ensureMapsLocked() {
	if pm.allowAll == nil {
		pm.allowAll = make(map[string]bool)
	}
	if pm.allowExact == nil {
		pm.allowExact = make(map[string]bool)
	}
	if pm.denyExact == nil {
		pm.denyExact = make(map[string]bool)
	}
}

// Grants returns the remembered allow/deny rules as canonical permissions.Grant
// slice. allowAll entries become tool-wide allow grants; allowRules/denyRules
// become tool:pattern grants. Source is set so UnifiedGrants can rank user
// rules above auto-learned ones.
func (pm *PermissionMemory) Grants() []permissions.Grant {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.grantsLocked()
}

// grantsLocked builds the grant slice; callers must hold pm.mu (read or
// write lock).
func (pm *PermissionMemory) grantsLocked() []permissions.Grant {
	var out []permissions.Grant
	for tool := range pm.allowAll {
		out = append(out, permissions.Grant{
			Tool:    tool,
			Pattern: "*",
			Allow:   true,
			Source:  permissions.SourceUserAllow,
			Label:   "from settings",
		})
	}
	for key := range pm.allowExact {
		tool, identity := splitExactKey(key)
		out = append(out, permissions.Grant{Tool: tool, Pattern: identity, Exact: true, Allow: true, Source: permissions.SourceUserAllow, Label: "from settings"})
	}
	for key := range pm.denyExact {
		tool, identity := splitExactKey(key)
		out = append(out, permissions.Grant{Tool: tool, Pattern: identity, Exact: true, Allow: false, Source: permissions.SourceUserDeny, Label: "from settings"})
	}
	for _, rule := range pm.allowRules {
		tool, pattern := parseRuleSpec(rule)
		out = append(out, permissions.Grant{
			Tool:    tool,
			Pattern: pattern,
			Allow:   true,
			Source:  permissions.SourceUserAllow,
			Label:   "from settings",
		})
	}
	for _, rule := range pm.denyRules {
		tool, pattern := parseRuleSpec(rule)
		out = append(out, permissions.Grant{
			Tool:    tool,
			Pattern: pattern,
			Allow:   false,
			Source:  permissions.SourceUserDeny,
			Label:   "from settings",
		})
	}
	// Map-backed exact and tool-wide rules must be deterministic. The permission
	// center renders this slice directly; stable ordering prevents redraws from
	// appearing to change policy and makes audit output reproducible.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		if out[i].Pattern != out[j].Pattern {
			return out[i].Pattern < out[j].Pattern
		}
		if out[i].Exact != out[j].Exact {
			return out[i].Exact
		}
		if out[i].Allow != out[j].Allow {
			return out[i].Allow
		}
		return out[i].Source < out[j].Source
	})
	return out
}

// Reset clears all allow/deny memory so the active rule set can be rebuilt.
// Rules previously mirrored into the primary store are removed from it;
// migrated persisted exact rules (which did not originate here) are left
// untouched.
func (pm *PermissionMemory) Reset() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	previous := pm.grantsLocked()
	pm.allowRules = nil
	pm.denyRules = nil
	pm.allowAll = make(map[string]bool)
	pm.allowExact = make(map[string]bool)
	pm.denyExact = make(map[string]bool)
	for _, g := range previous {
		pm.mirrorRemoveLocked(g)
	}
}

// AlwaysAllow marks a tool as always allowed.
func (pm *PermissionMemory) AlwaysAllow(toolName string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.ensureMapsLocked()
	canon := canonicalToolName(toolName)
	pm.allowAll[canon] = true
	pm.mirrorAddLocked(permissions.Grant{Tool: canon, Pattern: "*", Allow: true, Source: permissions.SourceUserAllow, Label: "from settings"})
}

// AlwaysAllowPattern adds a pattern rule (e.g. "bash:go *").
func (pm *PermissionMemory) AlwaysAllowPattern(pattern string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	spec := normalizeRuleSpec(pattern)
	pm.allowRules = append(pm.allowRules, spec)
	tool, pat := parseRuleSpec(spec)
	pm.mirrorAddLocked(permissions.Grant{Tool: tool, Pattern: pat, Allow: true, Source: permissions.SourceUserAllow, Label: "from settings"})
}

// AlwaysAllowExact remembers one literal tool action for the session. Glob
// metacharacters in the identity are never interpreted.
func (pm *PermissionMemory) AlwaysAllowExact(toolName, identity string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.ensureMapsLocked()
	pm.allowExact[exactRuleKey(toolName, identity)] = true
	pm.mirrorAddLocked(permissions.Grant{Tool: canonicalToolName(toolName), Pattern: identity, Exact: true, Allow: true, Source: permissions.SourceUserAllow, Label: "from settings"})
}

// AlwaysDeny marks a tool as always denied.
func (pm *PermissionMemory) AlwaysDeny(toolName string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	canon := canonicalToolName(toolName)
	pm.denyRules = append(pm.denyRules, canon+":*")
	pm.mirrorAddLocked(permissions.Grant{Tool: canon, Pattern: "*", Allow: false, Source: permissions.SourceUserDeny, Label: "from settings"})
}

// AlwaysDenyPattern adds a deny pattern rule.
func (pm *PermissionMemory) AlwaysDenyPattern(pattern string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	spec := normalizeRuleSpec(pattern)
	pm.denyRules = append(pm.denyRules, spec)
	tool, pat := parseRuleSpec(spec)
	pm.mirrorAddLocked(permissions.Grant{Tool: tool, Pattern: pat, Allow: false, Source: permissions.SourceUserDeny, Label: "from settings"})
}

// AlwaysDenyExact remembers one literal tool action for the session.
func (pm *PermissionMemory) AlwaysDenyExact(toolName, identity string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.ensureMapsLocked()
	pm.denyExact[exactRuleKey(toolName, identity)] = true
	pm.mirrorAddLocked(permissions.Grant{Tool: canonicalToolName(toolName), Pattern: identity, Exact: true, Allow: false, Source: permissions.SourceUserDeny, Label: "from settings"})
}

// AllowSpec applies an archive-style permission rule, e.g. "Bash(git:*)".
func (pm *PermissionMemory) AllowSpec(spec string) {
	toolName, pattern := parseRuleSpec(spec)
	if pattern == "" {
		pm.AlwaysAllow(toolName)
		return
	}
	pm.AlwaysAllowPattern(toolName + ":" + pattern)
}

// DenySpec applies an archive-style deny rule, e.g. "Write(*.env)".
func (pm *PermissionMemory) DenySpec(spec string) {
	toolName, pattern := parseRuleSpec(spec)
	if pattern == "" {
		pm.AlwaysDeny(toolName)
		return
	}
	pm.AlwaysDenyPattern(toolName + ":" + pattern)
}

// Check returns: true=allowed, false=denied, nil=ask user.
func (pm *PermissionMemory) Check(toolName string, summary string) *bool {
	return pm.CheckWithIdentity(toolName, summary, summary)
}

// CheckWithIdentity evaluates glob rules against the bounded display summary
// and exact rules against the complete canonical identity.
func (pm *PermissionMemory) CheckWithIdentity(toolName, summary, identity string) *bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	toolName = canonicalToolName(toolName)
	key := exactRuleKey(toolName, identity)
	if pm.denyExact[key] {
		f := false
		return &f
	}
	if pm.allowExact[key] {
		t := true
		return &t
	}

	for _, rule := range pm.denyRules {
		parts := strings.SplitN(rule, ":", 2)
		if len(parts) == 2 && parts[0] == toolName {
			if matchRulePattern(parts[1], summary) {
				f := false
				return &f
			}
		}
	}

	if pm.allowAll[toolName] {
		t := true
		return &t
	}

	for _, rule := range pm.allowRules {
		parts := strings.SplitN(rule, ":", 2)
		if len(parts) == 2 && parts[0] == toolName {
			if matchRulePattern(parts[1], summary) {
				t := true
				return &t
			}
		}
	}

	return nil // ask user
}

func exactRuleKey(toolName, identity string) string {
	return canonicalToolName(toolName) + "\x00" + identity
}

func splitExactKey(key string) (toolName, identity string) {
	parts := strings.SplitN(key, "\x00", 2)
	if len(parts) != 2 {
		return key, ""
	}
	return parts[0], parts[1]
}

type toolInvocation struct {
	name       string
	identity   string
	path       string
	command    string
	hasCommand bool
	needsAsk   bool
}

// inspectToolInvocation derives the canonical identity and command risk once.
// Every caller that renders, previews, or executes a tool request must use the
// same assessment so policy and UI cannot drift.
func inspectToolInvocation(name string, args map[string]interface{}) toolInvocation {
	inv := toolInvocation{name: canonicalToolName(name), identity: name}
	switch inv.name {
	case "Bash", "PowerShell":
		if cmd, ok := args["command"].(string); ok {
			inv.command = cmd
			inv.hasCommand = true
			inv.identity = cmd
		}
	case "Write", "Edit", "MultiEdit", "StructuredEdit", "NotebookEdit":
		if path, ok := pathArgument(args); ok {
			inv.path, inv.identity = path, path
		}
	case "Read", "SmartRead", "Outline", "LS":
		if path, ok := pathArgument(args); ok {
			inv.path, inv.identity = path, inv.name+" "+path
		}
	default:
		if args != nil {
			inv.identity = inv.name + " " + argumentsText(args)
		}
	}

	// These tools either mutate directly or pass model-controlled text to a
	// live shell. Shell commands only need a prompt when their content is not
	// confidently safe; malformed input is always treated as needing approval.
	switch inv.name {
	case "Write", "Edit", "NotebookEdit", "TerminalCreate", "TerminalSend":
		inv.needsAsk = true
	case "Bash":
		inv.needsAsk = !inv.hasCommand || tool.IsSuspicious(inv.command)
	case "PowerShell":
		inv.needsAsk = !inv.hasCommand || tool.IsSuspicious(inv.command) || tool.IsPowerShellSuspicious(inv.command)
	}
	return inv
}

// ruleName is one way for a rule to name a call: the tool, the text for its
// pattern and the identity for an exact rule.
type ruleName struct{ tool, text, identity string }

// ruleNames returns the names of a call that rules are held against. An allow
// rule has to cover one of real. A deny rule may hit any, also the path that a
// link was given as.
func ruleNames(tc ToolCallInfo) (real, other []ruleName) {
	inv := inspectToolInvocation(tc.Name, tc.Args)
	file := workFile(tc)
	if file == "" {
		real = []ruleName{{inv.name, inv.identity, inv.identity}}
		if remote, ok := strings.CutPrefix(inv.name, "mcp__"); ok {
			real = append(real, ruleName{"MCPTool", remote, ""})
		}
		if line, ok := shellLine(tc); ok && inv.name != "Bash" {
			// What Bash must not run, no other tool may run either.
			other = append(other, ruleName{"Bash", line, line})
		}
		return real, other
	}
	policy := ToolPolicyFor(inv.name)
	changes := hasCapability(policy, CapabilityFilesystemWrite) || hasCapability(policy, CapabilityFilesystemDelete)
	names := func(files []string) (out []ruleName) {
		for _, name := range files {
			identity := inv.identity
			if inv.path != "" {
				identity = strings.TrimSuffix(identity, inv.path) + name
			}
			out = append(out, ruleName{inv.name, name, identity})
			if changes && identity != name {
				// A stored rule against changes of a file is for every tool.
				other = append(other, ruleName{inv.name, name, name})
			}
		}
		return out
	}
	used, given := permissions.FileNames(tc.WorkingDir, file)
	real = names(used)
	written := names(given)
	return real, append(other, written...)
}

// rememberedIdentity is the identity that "always" is stored for. Behind a link
// it names the file that is used now, because the link may change later.
func rememberedIdentity(tc ToolCallInfo) string {
	identity := ToolIdentity(tc.Name, tc.Args)
	real, _ := ruleNames(tc)
	if slices.ContainsFunc(real, func(name ruleName) bool { return name.identity == identity }) {
		return identity
	}
	return real[0].identity
}

// workFile returns the file or directory that a built-in tool works on.
func workFile(tc ToolCallInfo) string {
	if !isKnownTool(tc.Name) {
		return ""
	}
	for _, key := range []string{"path", "file_path", "file", "destination"} {
		if file, _ := tc.Args[key].(string); file != "" {
			return file
		}
	}
	return ""
}

// shellLine returns the command that a call runs or types into a shell. Bash is
// only one of the tools for that.
func shellLine(tc ToolCallInfo) (line string, ok bool) {
	text := func(key string) string { s, _ := tc.Args[key].(string); return s }
	switch canonicalToolName(tc.Name) {
	case "Bash", "PowerShell", "Monitor", "TerminalCreate":
		return text("command"), true
	case "TerminalSend":
		return text("input"), true
	case "Jobs":
		return text("command"), text("action") == "run"
	case "Git":
		line = "git " + text("subcommand")
		args, _ := tc.Args["args"].([]any)
		for _, arg := range args {
			word := fmt.Sprint(arg)
			if word == "" || strings.ContainsFunc(word, func(r rune) bool {
				return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:=@%+,^~", r)
			}) {
				word = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
			}
			line += " " + word
		}
		return line, true
	}
	return "", false
}

// namedFiles returns the files that a call names, each by every name that a
// rule may know it by. It can't know the files that a command finds by itself.
func namedFiles(tc ToolCallInfo) []string {
	var files []string
	add := func(dir, name string) {
		real, written := permissions.FileNames(dir, name)
		for _, file := range slices.Concat(real, written) {
			if !slices.Contains(files, file) {
				files = append(files, file)
			}
		}
	}
	if line, ok := shellLine(tc); ok {
		dirs := []string{tc.WorkingDir}
		words := toolsafety.CommandWords(line)
		for i, word := range words {
			if i > 0 && slices.Contains([]string{"cd", "pushd", "-C"}, words[i-1]) {
				if !filepath.IsAbs(word) {
					word = filepath.Join(dirs[len(dirs)-1], word)
				}
				dirs = append(dirs, word)
			}
			for _, dir := range dirs {
				if !strings.ContainsAny(word, "/.") {
					// Most words are no files.
					if _, err := os.Lstat(filepath.Join(dir, word)); err != nil {
						continue
					}
				}
				add(dir, word)
			}
		}
		return files
	}
	known := isKnownTool(tc.Name)
	var search func(key string, value any)
	search = func(key string, value any) {
		switch value := value.(type) {
		case string:
			switch {
			case key == "patch":
				for line := range strings.Lines(value) {
					if _, name, ok := strings.Cut(line, " File:"); ok && strings.HasPrefix(line, "*** ") {
						add(tc.WorkingDir, strings.TrimSpace(name))
					}
				}
			case value == "" || strings.ContainsAny(value, "\n") || strings.Contains(value, "://"):
			case !known || fileArgumentRe.MatchString(key):
				add(tc.WorkingDir, value)
			}
		case []any:
			for _, item := range value {
				search(key, item)
			}
		case map[string]any:
			for key, item := range value {
				search(key, item)
			}
		}
	}
	search("", tc.Args)
	return files
}

// fileArgumentRe matches the names of arguments in which the built-in tools
// take files and directories.
var fileArgumentRe = regexp.MustCompile(`path|file|dir$|destination|^root$|^cwd$|^source$`)

// changesFile reports whether a rule against writing or editing one file is
// meant for a call. A rule for all calls of Write says nothing about a file.
func changesFile(tool, pattern string) bool {
	return (tool == "Write" || tool == "Edit") && pattern != "" && pattern != "*"
}

// changedFiles returns the files that a call names if its tool changes files.
func changedFiles(tc ToolCallInfo) []string {
	policy := ToolPolicyFor(tc.Name)
	if !hasCapability(policy, CapabilityFilesystemWrite) && !hasCapability(policy, CapabilityFilesystemDelete) {
		return nil
	}
	return namedFiles(tc)
}

// argumentsText writes the arguments of a call, always in the same order.
func argumentsText(args map[string]interface{}) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return fmt.Sprint(args)
	}
	return strings.TrimSpace(b.String())
}

// toolNeedsPermission returns true for tools that modify state or need
// command-specific scrutiny before execution.
func ToolNeedsPermission(name string, args map[string]interface{}) bool {
	return inspectToolInvocation(name, args).needsAsk
}

func toolIdentity(name string, args map[string]interface{}) string {
	return inspectToolInvocation(name, args).identity
}

func toolSummary(name string, args map[string]interface{}) string {
	inv := inspectToolInvocation(name, args)
	if inv.path == "" && len(inv.identity) > 120 {
		return toolsafety.TruncateToUTF8Boundary(inv.identity, 120) + "..."
	}
	return strings.TrimSuffix(inv.identity, " {}")
}

// ToolIdentity returns the complete canonical action identity used by exact
// permission rules. It is never truncated.
func ToolIdentity(name string, args map[string]interface{}) string {
	return toolIdentity(name, args)
}

// ToolSummary generates a human-readable, bounded summary of what a tool call
// will do. Matching rules use this stable display form; exact rules use the
// complete ToolIdentity instead.
func ToolSummary(name string, args map[string]interface{}) string {
	return toolSummary(name, args)
}

// ActionRisk returns the risk of the concrete invocation, not merely the
// maximum capability of its tool. A shell is high-capability, but a clearly
// non-suspicious command is medium risk; malformed or suspicious shell calls
// remain high risk and therefore fail closed in presentation and inspection.
func ActionRisk(toolName string, args map[string]interface{}) RiskLevel {
	policy := ToolPolicyFor(toolName)
	canonical := canonicalToolName(toolName)
	if canonical != "Bash" && canonical != "PowerShell" {
		if policy.DefaultRisk == "" {
			return RiskMedium
		}
		return policy.DefaultRisk
	}
	inv := inspectToolInvocation(toolName, args)
	if !inv.hasCommand || strings.TrimSpace(inv.command) == "" || inv.needsAsk {
		return RiskHigh
	}
	return RiskMedium
}

// ActionText returns all that a call is about to do: the command it runs, the
// file it uses or its whole input. ToolSummary cuts this short, which is no
// basis for a decision.
func ActionText(name string, args map[string]interface{}) string {
	if line, ok := shellLine(ToolCallInfo{Name: name, Args: args}); ok && line != "" {
		return line
	}
	return toolIdentity(name, args)
}

// FormatPermissionDisplay builds the multi-line body of a permission prompt.
// action is what ActionText returns for the call, with secrets redacted.
func FormatPermissionDisplay(toolName, action string) string {
	policy := ToolPolicyFor(toolName)
	risk := string(ActionRisk(toolName, map[string]interface{}{"command": action}))
	why := permissionWhyLine(toolName, RiskLevel(risk), policy)
	displaySummary := sanitizePermissionDisplay(strings.TrimPrefix(action, toolName+" "))
	if displaySummary == "" {
		displaySummary = toolName
	}
	return fmt.Sprintf("[%s risk] %s\n%s\nEffects: %s\n%s", strings.ToUpper(risk), canonicalToolName(toolName), displaySummary, formatCapabilities(policy.Capabilities), why)
}

// sanitizePermissionDisplay protects the approval UI from terminal control
// sequences and layout spoofing in model/tool arguments. Policy matching must
// continue to use the unsanitized canonical identity; this is presentation-only.
func sanitizePermissionDisplay(summary string) string {
	clean := permissionANSIRe.ReplaceAllString(summary, "")
	var b strings.Builder
	for _, r := range clean {
		switch {
		case r == '\n' || r == '\r':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			// Drop invisible/control characters, including bidi overrides.
		default:
			b.WriteRune(r)
		}
	}
	return shortenPermissionDisplay(strings.TrimSpace(b.String()))
}

// maxPermissionDisplay is some screens full of text. More than that nobody
// reads before answering, so the prompt says that there is more.
const maxPermissionDisplay = 8000

func shortenPermissionDisplay(value string) string {
	runes := []rune(value)
	hidden := len(runes) - maxPermissionDisplay
	if hidden <= 0 {
		return value
	}
	half := maxPermissionDisplay / 2
	return fmt.Sprintf("%s [%d CHARACTERS NOT SHOWN] %s", string(runes[:half]), hidden, string(runes[half+hidden:]))
}

func permissionWhyLine(toolName string, risk RiskLevel, policy ToolPolicy) string {
	switch risk {
	case RiskHigh:
		if canonicalToolName(toolName) == "Bash" || canonicalToolName(toolName) == "PowerShell" {
			return "Why: shell can change your system — review the command before allowing."
		}
		return "Why: high-impact action needs your confirmation."
	case RiskMedium:
		if hasCapability(policy, CapabilityFilesystemWrite) || hasCapability(policy, CapabilityFilesystemDelete) {
			return "Why: this can modify or delete project files."
		}
		return "Why: this can change project state."
	default:
		return "Why: current autonomy settings require confirmation for this tool."
	}
}

func hasCapability(policy ToolPolicy, want Capability) bool {
	for _, c := range policy.Capabilities {
		if c == want {
			return true
		}
	}
	return false
}

func formatCapabilities(capabilities []Capability) string {
	if len(capabilities) == 0 {
		return "none declared"
	}
	values := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		values = append(values, string(capability))
	}
	return strings.Join(values, ", ")
}

func pathArgument(args map[string]interface{}) (string, bool) {
	if p, ok := args["path"].(string); ok && p != "" {
		return p, true
	}
	if p, ok := args["file_path"].(string); ok && p != "" {
		return p, true
	}
	return "", false
}

// savedFile returns the file in which a network tool saves its result, or "".
func savedFile(toolName string, args map[string]interface{}) string {
	switch toolName {
	case "Download":
		path, _ := args["destination"].(string)
		return path
	case "Screenshot", "Browser":
		path, _ := args["path"].(string)
		return path
	}
	return ""
}

// isSafeFileWrite reports whether writing to path is safe to auto-approve
// without a prompt: it must stay inside the workspace, must not touch a
// sensitive/secret file, and must not live under .git. All of that is also for
// the file behind a link. Mirrors the Bash classifier's safe/unsafe split for
// file mutations (proposal E).
func isSafeFileWrite(workspace, path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	real, written := permissions.FileNames(workspace, path)
	for _, names := range [][]string{real, written} {
		inside := slices.ContainsFunc(names, func(name string) bool { return !filepath.IsAbs(name) })
		if !inside || slices.ContainsFunc(names, isGuardedFile) {
			return false
		}
	}
	return true
}

// isGuardedFile reports whether a file may hold secrets or belongs to Git.
func isGuardedFile(path string) bool {
	if tool.IsSensitivePath(path) != "" {
		return true
	}
	base := strings.ToLower(filepath.Base(path))
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".crt"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	for _, needle := range []string{"credential", "secret", "token", "password"} {
		if strings.Contains(base, needle) {
			return true
		}
	}
	return slices.Contains(strings.Split(filepath.ToSlash(path), "/"), ".git")
}

func canonicalToolName(name string) string {
	return permissions.CanonicalToolName(name)
}

func parseRuleSpec(spec string) (toolName, pattern string) {
	return permissions.SplitToolRule(spec)
}

func normalizeRuleSpec(spec string) string {
	toolName, pattern := parseRuleSpec(spec)
	return canonicalToolName(toolName) + ":" + normalizeRulePattern(pattern)
}

func normalizeRulePattern(pattern string) string {
	pattern = strings.TrimSpace(pattern)
	if strings.HasSuffix(pattern, ":*") {
		return strings.TrimSuffix(pattern, ":*") + " *"
	}
	return pattern
}

func matchRulePattern(pattern, summary string) bool {
	if pattern == "*" {
		return true
	}
	if matched, _ := filepath.Match(pattern, summary); matched {
		return true
	}
	if strings.HasSuffix(pattern, " *") {
		prefix := strings.TrimSuffix(pattern, " *")
		return summary == prefix || strings.HasPrefix(summary, prefix+" ")
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(summary, pattern[:len(pattern)-1])
	}
	return pattern == summary
}

// permissionAuditLog is a fixed-size ring buffer of recent permission
// decisions, surfaced via "/autonomy audit". It is safe for concurrent use.
type permissionAuditLog struct {
	mu      sync.Mutex
	entries []auditEntry
	head    int
	full    bool
}

// auditEntry records one permission decision for the audit trail.
type auditEntry struct {
	Time    time.Time
	Tool    string
	Summary string
	Outcome DecisionOutcome
	Reason  DecisionReason
}

// newPermissionAuditLog creates a ring buffer holding the most recent cap
// decisions.
func newPermissionAuditLog(cap int) *permissionAuditLog {
	if cap <= 0 {
		cap = 256
	}
	return &permissionAuditLog{entries: make([]auditEntry, cap)}
}

// record appends a decision to the ring buffer.
func (l *permissionAuditLog) record(tool, summary string, outcome DecisionOutcome, reason DecisionReason) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries[l.head] = auditEntry{
		Time:    time.Now(),
		Tool:    tool,
		Summary: summary,
		Outcome: outcome,
		Reason:  reason,
	}
	l.head++
	if l.head >= len(l.entries) {
		l.head = 0
		l.full = true
	}
}

// Recent returns the most recent n entries in chronological order (oldest
// first). If n exceeds the buffer size, the entire buffer is returned.
func (l *permissionAuditLog) Recent(n int) []auditEntry {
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
	out := make([]auditEntry, 0, n)
	// Oldest entry index.
	start := l.head - n
	if start < 0 {
		start += len(l.entries)
	}
	for i := 0; i < n; i++ {
		idx := (start + i) % len(l.entries)
		out = append(out, l.entries[idx])
	}
	return out
}

// Format returns a human-readable audit trail for display.
func (l *permissionAuditLog) Format(n int) string {
	if l == nil {
		return "Audit log disabled."
	}
	entries := l.Recent(n)
	if len(entries) == 0 {
		return "No permission decisions recorded yet."
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Permission Audit (last %d):\n", len(entries)))
	for _, e := range entries {
		b.WriteString(fmt.Sprintf("  [%s] %s %s → %s (%s)\n",
			e.Time.Format("15:04:05"), e.Tool, e.Summary, e.Outcome, e.Reason))
	}
	return b.String()
}
