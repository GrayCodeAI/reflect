package safety

import (
	"strings"
	"sync"
)

// AutonomyProfile holds the derived permission flags for an autonomy level,
// with optional per-flag overrides. It is the single source of truth for
// "should this tool call prompt the user at the current tier?".
//
// The level still derives the default flags, but users can override individual
// flags (e.g. "Full but still ask for network") via AutonomyOverrides in
// settings without changing their tier.
type AutonomyProfile struct {
	Level           AutonomyLevel
	AutoContinue    bool
	AutoApplyEdits  bool
	AutoExecuteBash bool
	AutoCommit      bool
	AutoNetwork     bool // gates WebFetch, WebSearch, external API tools

	// overrides records which flags were explicitly set by the user so the
	// picker/UI can show "customized" and reset can clear them.
	// overrides stores the explicit flag values. Key presence, rather than the
	// value, records whether a flag was customized because false is a valid
	// user choice.
	overrides map[string]bool
	mu        sync.RWMutex
}

// Clone returns an independent profile snapshot. Callers can inspect or
// modify the clone without racing the live session policy.
func (p *AutonomyProfile) Clone() *AutonomyProfile {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return &AutonomyProfile{
		Level:           p.Level,
		AutoContinue:    p.AutoContinue,
		AutoApplyEdits:  p.AutoApplyEdits,
		AutoExecuteBash: p.AutoExecuteBash,
		AutoCommit:      p.AutoCommit,
		AutoNetwork:     p.AutoNetwork,
		overrides:       cloneBoolMap(p.overrides),
	}
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

// ProfileFromLevel derives the default profile for an autonomy level.
// Legacy intermediate values (Basic=1, Full=3) are normalized onto the
// collapsed modes first, so a migrated Full profile behaves as Semi-auto
// and a migrated Basic profile behaves as Manual.
func ProfileFromLevel(level AutonomyLevel) *AutonomyProfile {
	level = NormalizeAutonomyLevel(level)
	return &AutonomyProfile{
		Level:           level,
		AutoContinue:    level >= AutonomySemiAuto,
		AutoApplyEdits:  level >= AutonomySemiAuto,
		AutoExecuteBash: level >= AutonomyYOLO,
		AutoCommit:      level >= AutonomyYOLO,
		// AutoNetwork defaults to true for all modes except Manual (where
		// everything asks anyway).
		AutoNetwork: level >= AutonomySemiAuto,
		overrides:   make(map[string]bool),
	}
}

// ApplyOverrides merges a map of flag-name → bool onto the profile. Unknown
// keys are ignored. This is called at session start from settings.AutonomyOverrides.
func (p *AutonomyProfile) ApplyOverrides(overrides map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.overrides == nil {
		p.overrides = make(map[string]bool)
	}
	for k, v := range overrides {
		p.setFlag(k, v)
	}
}

// Override sets a single flag by name. Returns false if the name is unknown.
func (p *AutonomyProfile) Override(flag string, val bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setFlag(flag, val)
}

// setFlag is the unlocked helper. Returns false for unknown flag names.
func (p *AutonomyProfile) setFlag(flag string, val bool) bool {
	// Normalize: lowercase, strip spaces/underscores/hyphens so "auto_execute_bash",
	// "auto-execute-bash", "autoExecuteBash" all match.
	norm := strings.ToLower(strings.TrimSpace(flag))
	norm = strings.ReplaceAll(norm, "_", "")
	norm = strings.ReplaceAll(norm, "-", "")
	norm = strings.ReplaceAll(norm, " ", "")
	switch norm {
	case "autocontinue":
		p.AutoContinue = val
	case "autoapplyedits":
		p.AutoApplyEdits = val
	case "autoexecutebash":
		p.AutoExecuteBash = val
	case "autocommit":
		p.AutoCommit = val
	case "autonetwork":
		p.AutoNetwork = val
	default:
		return false
	}
	p.overrides[norm] = val
	return true
}

// IsOverridden reports whether a flag was explicitly set by the user.
func (p *AutonomyProfile) IsOverridden(flag string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	norm := strings.ToLower(strings.TrimSpace(flag))
	norm = strings.ReplaceAll(norm, "_", "")
	norm = strings.ReplaceAll(norm, "-", "")
	norm = strings.ReplaceAll(norm, " ", "")
	_, ok := p.overrides[norm]
	return ok
}

// Overrides returns a copy of the override set (for persistence/display).
func (p *AutonomyProfile) Overrides() map[string]bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]bool, len(p.overrides))
	for k, v := range p.overrides {
		out[k] = v
	}
	return out
}

// NeedsPermission decides whether a tool call should prompt the user, consulting
// the profile's flags and overrides.
//
// isSafe indicates the specific Bash invocation was classified as safe (e.g.
// read-only git). Network tools are gated by AutoNetwork; isSafe is false when
// the call saves a file in a place that a write has to ask for.
func (p *AutonomyProfile) NeedsPermission(toolName string, isSafe bool) bool {
	p.mu.RLock()
	level := p.Level
	autoBash := p.AutoExecuteBash
	autoNetwork := p.AutoNetwork
	bashOverriddenOff := false
	if v, ok := p.overrides["autoexecutebash"]; ok && !v {
		bashOverriddenOff = true
	}
	p.mu.RUnlock()

	switch NormalizeAutonomyLevel(level) {
	case AutonomyYOLO:
		return false
	case AutonomySemiAuto:
		if isReadOnlyTool(toolName) {
			return false
		}
		// Writes are auto-allowed in Semi-auto only when the file-write
		// classifier marks them safe (within project, not a secrets file).
		// Unsafe writes prompt the user.
		if isWriteTool(toolName) {
			return !isSafe
		}
		if isNetworkTool(toolName) {
			return !autoNetwork || !isSafe
		}
		// Bash: safe (read-only) commands auto-allow; otherwise ask unless
		// explicitly overridden on, so common read-only shell calls
		// (ls, git status/log/diff, cat, ...) do not prompt in Semi-auto.
		if isShellExecutionTool(toolName) {
			if isSafe {
				// An explicit auto_execute_bash=false override always asks,
				// even for safe commands.
				return bashOverriddenOff
			}
			return !autoBash
		}
		return true
	default: // Manual (and legacy Basic, normalized onto Manual)
		return true
	}
}

// isShellExecutionTool reports whether a tool executes a model-supplied
// string in a shell (Bash, PowerShell, or the persistent-terminal tools).
// These share the same autoBash override and safe-command gating.
func isShellExecutionTool(toolName string) bool {
	switch canonicalToolName(toolName) {
	case "Bash", "PowerShell", "TerminalCreate", "TerminalSend":
		return true
	}
	return false
}

// isNetworkTool reports whether a tool performs outbound network access.
func isNetworkTool(toolName string) bool {
	switch canonicalToolName(toolName) {
	case "WebFetch", "WebSearch", "Browser", "Screenshot", "Download", "DependencyAudit", "GitHub":
		return true
	}
	return false
}

// isWriteTool reports whether a tool creates or modifies files.
func isWriteTool(toolName string) bool {
	switch canonicalToolName(toolName) {
	case "Write", "Edit", "StructuredEdit", "MultiEdit", "FileEdit", "NotebookEdit":
		return true
	}
	return false
}

// isReadOnlyTool reports whether a tool only reads state.
func isReadOnlyTool(toolName string) bool {
	switch canonicalToolName(toolName) {
	case "RemoteRead", "RemoteList", "Read", "LS", "Glob", "Grep", "Skill", "SmartReader", "SmartRead", "Outline", "ToolHealth", "CodeSearch", "CodeGraph", "Impact", "GitHistory":
		return true
	}
	return false
}
