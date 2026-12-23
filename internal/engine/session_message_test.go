package engine

import (
	"errors"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestMessageToAnotherSessionWaitsForItsLock(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if err := session.Save(&session.Session{ID: "other", Messages: []session.Message{{Role: "user", Content: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	s := NewSession("", "", "test", tool.NewRegistry())
	messages := func() int {
		t.Helper()
		other, err := session.Load("other")
		if err != nil {
			t.Fatal(err)
		}
		return len(other.Messages)
	}

	lock, err := session.AcquireExistingLock("other")
	if err != nil {
		t.Fatal(err)
	}
	var locked *session.SessionLockedError
	if err := s.sendToOtherSession(t.Context(), "other", "news"); !errors.As(err, &locked) || messages() != 1 {
		t.Errorf("with the session open elsewhere: %v, %d messages", err, messages())
	}
	lock.Release()
	if err := s.sendToOtherSession(t.Context(), "other", "news"); err != nil || messages() != 2 {
		t.Errorf("with the session closed: %v, %d messages", err, messages())
	}
}
