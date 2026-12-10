package cmd

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/session"
)

// spaceLabelRe bounds a Space group label: short, printable, no separators
// that would confuse picker display or "space:<name>" filtering.
var spaceLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// validateExecSpace validates the --space value and its flag combination.
func validateExecSpace(space string, fanout int) error {
	if space == "" {
		return nil
	}
	if !spaceLabelRe.MatchString(space) {
		return fmt.Errorf("--space %q is invalid (letters, digits, '.', '_', '-', max 32 chars)", space)
	}
	if fanout > 1 {
		return fmt.Errorf("--space is not supported with --fanout")
	}
	return nil
}

// applyExecSpace sets the record's Space group when --space was given.
// Resumed sessions keep their existing space unless overridden here; the
// value persists via persistExecSession → session.Save.
func applyExecSpace(record *session.Session, space string) {
	if record == nil {
		return
	}
	if strings.TrimSpace(space) != "" {
		record.Space = space
	}
}
