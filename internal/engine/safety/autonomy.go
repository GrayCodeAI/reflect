package safety

import (
	"strings"
)

// AutonomyLevel controls how much the agent can do without asking the user.
//
// There are exactly three canonical modes (P0-1 permission collapse):
//
//	Manual    — prompts for permission on every tool call (formerly Supervised).
//	Semi-auto — safe reads/writes and read-only-shaped shell commands
//	            auto-approve; everything else asks (formerly Semi).
//	YOLO      — never prompts; hooks, governance, never-allow, the spec
//	            workflow guard, and the destructive-command hard floor still
//	            apply (formerly YOLO).
//
// The numeric values are sparse on purpose (0 / 2 / 4): they preserve the
// persisted settings encoding for the modes that keep their tier, and the
// retired intermediate values 1 (Basic/Scout) and 3 (Full/Operator) migrate
// onto Manual and Semi-auto respectively — always in the stricter direction,
// never loosening a persisted choice. See NormalizeAutonomyLevel and
// MigrateLegacyAutonomyValue.
type AutonomyLevel int

const (
	// AutonomyManual prompts for permission on every tool call.
	AutonomyManual AutonomyLevel = 0
	// AutonomySemiAuto auto-approves safe reads/writes and safe shell
	// commands; risky actions ask first.
	AutonomySemiAuto AutonomyLevel = 2
	// AutonomyYOLO never prompts (still subject to the hard floor).
	AutonomyYOLO AutonomyLevel = 4
)

// Deprecated legacy tier names, kept as aliases of the collapsed modes so
// persisted settings and existing callers keep compiling and loading. They
// are migrated onto the canonical modes by NormalizeAutonomyLevel /
// MigrateLegacyAutonomyValue; new code should use the canonical names.
const (
	// Deprecated: use AutonomyManual.
	AutonomySupervised = AutonomyManual
	// Deprecated: Basic (Scout) collapsed into AutonomyManual.
	AutonomyBasic = AutonomyManual
	// Deprecated: use AutonomySemiAuto.
	AutonomySemi = AutonomySemiAuto
	// Deprecated: Full (Operator) collapsed into AutonomySemiAuto.
	AutonomyFull = AutonomySemiAuto
	// AutonomyAuto is an alias for AutonomyYOLO (unattended mode).
	AutonomyAuto = AutonomyYOLO
)

// DefaultAutonomyLevel is the single default autonomy mode for new installs.
// Every entry point that needs a default — session startup, the permissions
// center reset, and permission inspection — uses this constant (via the
// cmd-level DefaultAutonomy, which aliases it) instead of naming its own
// tier. It is the Semi-auto-equivalent mode.
const DefaultAutonomyLevel = AutonomySemiAuto

// AllAutonomyLevels returns the canonical modes in cycle order
// (Manual → Semi-auto → YOLO). UI surfaces (Ctrl+L cycle, tier picker,
// status bar) all iterate this one list so they always show the same
// three modes.
func AllAutonomyLevels() []AutonomyLevel {
	return []AutonomyLevel{AutonomyManual, AutonomySemiAuto, AutonomyYOLO}
}

// NormalizeAutonomyLevel maps any level — including the retired legacy
// values 1 (Basic) and 3 (Full) and out-of-range values — onto a canonical
// mode. Migration is always toward asking (stricter or equal): Basic
// becomes Manual, Full becomes Semi-auto, and unknown values fail closed
// at Manual.
func NormalizeAutonomyLevel(level AutonomyLevel) AutonomyLevel {
	switch level {
	case AutonomySemiAuto, 3: // Semi, legacy Full/Operator
		return AutonomySemiAuto
	case AutonomyYOLO:
		return AutonomyYOLO
	default: // Manual, Supervised, legacy Basic (1), and anything invalid
		return AutonomyManual
	}
}

// MigrateLegacyAutonomyValue converts a persisted settings integer onto a
// canonical mode. Legacy encoding was 0=Supervised, 1=Basic, 2=Semi,
// 3=Full, 4=YOLO; the collapsed encoding keeps 0, 2 and 4 and migrates
// 1→Manual and 3→Semi-auto. The mapping is idempotent for canonical
// values, so it is safe to apply on every settings load.
func MigrateLegacyAutonomyValue(n int) AutonomyLevel {
	return NormalizeAutonomyLevel(AutonomyLevel(n))
}

// ParseAutonomyLevel converts a string name or number to an AutonomyLevel.
// Canonical names are "manual", "semi-auto" and "yolo"; the retired names
// (supervised, basic, semi, full, always-ask, scout, builder, operator,
// autonomous, accept-edits, dont-ask, …) are accepted as deprecated
// aliases and migrate onto the canonical modes. Unknown or empty values
// fail closed at Manual. Installs that leave the tier unset do not parse
// an empty string — session/inspection entry points substitute
// DefaultAutonomyLevel instead.
func ParseAutonomyLevel(s string) AutonomyLevel {
	level, _ := LookupAutonomyLevel(s)
	return level
}

// LookupAutonomyLevel is ParseAutonomyLevel for input that somebody typed: it
// also reports whether the name is known.
func LookupAutonomyLevel(s string) (level AutonomyLevel, known bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	// normalize separators
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, " ", "")
	switch s {
	case "0", "1", "manual", "supervised", "basic", "alwaysask", "ask", "scout", "read":
		return AutonomyManual, true
	case "2", "3", "semiauto", "semi", "acceptedits", "builder", "edit", "full", "operator", "run":
		return AutonomySemiAuto, true
	case "4", "yolo", "dontask", "autonomous", "auto", "unattended":
		return AutonomyYOLO, true
	default:
		return AutonomyManual, false
	}
}

// String returns the canonical human-readable name of an autonomy level.
// Legacy values (1, 3) report their migrated mode.
func (l AutonomyLevel) String() string {
	switch NormalizeAutonomyLevel(l) {
	case AutonomySemiAuto:
		return "semi-auto"
	case AutonomyYOLO:
		return "yolo"
	default:
		return "manual"
	}
}
