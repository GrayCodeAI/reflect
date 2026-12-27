package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Notes belong to the exact workspace selected by the user, not the shared
// account memory index. Worktrees and similarly named projects stay separate.
const maxNoteBytes = 4096

func notesPath(dir string) string {
	return filepath.Join(storage.ProjectStateDir(dir), "notes.txt")
}

func validateNotes(text string) error {
	if !utf8.ValidString(text) || len(text) > maxNoteBytes || strings.TrimSpace(text) == "" {
		return fmt.Errorf("use 1–%d bytes of UTF-8 text", maxNoteBytes)
	}
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return errors.New("remove control characters from project notes")
		}
	}
	if safety.NewOutputRedactor().Redact(text) != text {
		return errors.New("remove possible credentials before saving project notes")
	}
	return nil
}

func SetProjectNotes(dir, text string) error {
	text = strings.TrimSpace(text)
	if err := validateNotes(text); err != nil {
		return err
	}
	path := notesPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return safewrite.WriteFile(path, []byte(text))
}

func ClearProjectNotes(dir string) error {
	err := os.Remove(notesPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func ProjectNotes(dir string) (string, error) {
	path := notesPath(dir)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxNoteBytes {
		return "", errors.New("invalid project notes file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if err := validateNotes(string(data)); err != nil {
		return "", err
	}
	return string(data), nil
}

// EnableProjectNotes is set once at startup for local workspace hosts.
func (s *Session) EnableProjectNotes() { s.projectNotes = true }

func (s *Session) notesForPrompt() string {
	if !s.projectNotes || s.evalStateDir != "" || s.operatorPrompt() != nil {
		return ""
	}
	notes, err := ProjectNotes(s.WorkingDir())
	if err != nil || notes == "" {
		return ""
	}
	return "\n\n## User project notes\n" + notes
}
