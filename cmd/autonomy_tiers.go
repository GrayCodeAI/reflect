package cmd

import (
	"fmt"
	"image/color"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	lipgloss "charm.land/lipgloss/v2"
)

// autonomyTiers is the Ctrl+L cycle: exactly the three canonical modes
// (Manual → Semi-auto → YOLO), in the same order shown by the tier picker
// and the status bar (see safety.AllAutonomyLevels). There is no hidden
// fourth stop and no double-press guard: landing on Manual only ever asks
// more, never less.
var autonomyTiers = safety.AllAutonomyLevels()

// DefaultAutonomy is the default host-execution permission mode for new
// installs. It aliases the single exported default in the safety package
// so session startup, the permissions-center reset, and permission
// inspection all use the same tier.
const DefaultAutonomy = safety.DefaultAutonomyLevel

// yoloConfirmToken is the exact string a user must type (case-insensitive) to
// confirm entry into YOLO unattended mode via the picker.
const yoloConfirmToken = "continue"

func autonomyTierName(level safety.AutonomyLevel) string {
	switch safety.NormalizeAutonomyLevel(level) {
	case safety.AutonomySemiAuto:
		return "Semi-auto"
	case safety.AutonomyYOLO:
		return "YOLO"
	default:
		return "Manual"
	}
}

func autonomyTierIndex(level safety.AutonomyLevel) int {
	level = safety.NormalizeAutonomyLevel(level)
	for i, l := range autonomyTiers {
		if l == level {
			return i
		}
	}
	// Fall back to the default mode's slot (Semi-auto).
	for i, l := range autonomyTiers {
		if l == DefaultAutonomy {
			return i
		}
	}
	return 0
}

// nextAutonomyTier returns the next mode in the Ctrl+L cycle through
// exactly the three canonical modes.
func nextAutonomyTier(level safety.AutonomyLevel) safety.AutonomyLevel {
	idx := autonomyTierIndex(level)
	return autonomyTiers[(idx+1)%len(autonomyTiers)]
}

// autonomyTierDescription is short copy shown when the user changes tier (ctrl+L).
func autonomyTierDescription(level safety.AutonomyLevel) string {
	switch safety.NormalizeAutonomyLevel(level) {
	case safety.AutonomySemiAuto:
		return "Safe file changes and read-only commands auto-approve — risky actions ask first"
	case safety.AutonomyYOLO:
		return "Minimal prompts — only the highest-risk actions stop (never-allow and destructive commands still blocked)"
	default:
		return "Prompts for permission on every tool call"
	}
}

func autonomyTierColor(level safety.AutonomyLevel) color.Color {
	switch safety.NormalizeAutonomyLevel(level) {
	case safety.AutonomySemiAuto:
		return tierEdit
	case safety.AutonomyYOLO:
		return tierTrust
	default:
		return textDisabled
	}
}

func autonomyTierStyle(level safety.AutonomyLevel) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(autonomyTierColor(level)).Bold(true).Inline(true)
}

func renderAutonomyTierLabel(level safety.AutonomyLevel) string {
	return autonomyTierStyle(level).Render(autonomyTierName(level))
}

func formatAutonomyTierMessage(level safety.AutonomyLevel) string {
	return fmt.Sprintf("Autonomy %s — %s", renderAutonomyTierLabel(level), autonomyTierDescription(level))
}

// autonomyFromSettings converts a persisted autonomy integer onto a
// canonical mode. Legacy values migrate here too (1→Manual, 3→Semi-auto),
// so settings that bypass LoadSettings' migration (direct literals,
// overrides) still resolve correctly. The zero value doubles as both
// Manual and the historical "unset" sentinel: callers that must
// distinguish unset from explicit Manual check AutonomyExplicit first
// (see resolveAutonomyFromSettings).
func autonomyFromSettings(n int) safety.AutonomyLevel {
	return safety.MigrateLegacyAutonomyValue(n)
}

// resolveAutonomyFromSettings is the single settings→mode resolution used
// by session startup and permission inspection: an explicit choice always
// wins (including explicit Manual), a persisted non-zero value migrates
// onto the canonical modes, and otherwise the one default
// (DefaultAutonomyLevel, Semi-auto) applies.
func resolveAutonomyFromSettings(autonomy int, explicit bool) safety.AutonomyLevel {
	if explicit || autonomy != 0 {
		return safety.MigrateLegacyAutonomyValue(autonomy)
	}
	return DefaultAutonomy
}
