package session

import (
	"fmt"
	"path/filepath"
)

const maxSessionIDLength = 128

// idElem returns a session ID as exactly one path element inside its parent
// directory. Callers validate IDs with ValidateID first, so for real IDs this
// is the ID unchanged; cleaning it as an absolute path additionally guarantees
// that no input, including ".." or a separator, can address another directory
// or the parent itself; such input maps to a name no valid ID can take.
func idElem(id string) string {
	elem := filepath.Base(filepath.Clean("/" + id))
	if elem == string(filepath.Separator) || elem == "." {
		return "#invalid-session-id"
	}
	return elem
}

// ValidateID rejects session identifiers that are unsafe to use in file paths.
func ValidateID(id string) error {
	if id == "" {
		return fmt.Errorf("session ID is required")
	}
	if len(id) > maxSessionIDLength {
		return fmt.Errorf("session ID exceeds %d characters", maxSessionIDLength)
	}
	if id == "." || id == ".." {
		return fmt.Errorf("session ID %q is reserved", id)
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' {
			continue
		}
		return fmt.Errorf("session ID contains invalid character %q", r)
	}
	return nil
}

// ValidID reports whether id is safe to use as a session identifier.
func ValidID(id string) bool {
	return ValidateID(id) == nil
}
