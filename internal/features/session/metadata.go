package session

import (
	"os"
	"path/filepath"

	store "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Rename changes the durable filename for a session after validating the new
// identifier.
func Rename(oldID, newID string) error {
	return RenameIn(storage.SessionsDir(), oldID, newID)
}

// RenameIn is the injectable-directory form used by tests and alternate
// storage layouts.
func RenameIn(dir, oldID, newID string) error {
	return store.RenameInDir(dir, oldID, newID)
}

// SetSpace assigns (or clears, with "") a session's local Space group
// label (G43). It loads the durable session, updates the additive Space
// field, and saves it back through the normal store path.
func SetSpace(id, space string) error {
	sess, err := store.Load(id)
	if err != nil {
		return err
	}
	sess.Space = space
	return store.Save(sess)
}

// AddTag appends a label to a session's durable tag file.
func AddTag(id, label string) error {
	return AddTagIn(storage.SessionsDir(), id, label)
}

// AddTagIn is the injectable-directory form used by tests and alternate
// storage layouts.
func AddTagIn(dir, id, label string) (retErr error) {
	tagPath := filepath.Join(dir, filepath.Base(id)+".tags")
	f, err := os.OpenFile(tagPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- path is constrained to the session directory
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); retErr == nil {
			retErr = closeErr
		}
	}()
	_, retErr = f.WriteString(label + "\n")
	return retErr
}
