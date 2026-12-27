package cmd

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// resumeInNewWindow starts a chat the way `reflect --resume id` does.
func resumeInNewWindow(t *testing.T, id string) (*chatModel, error) {
	t.Helper()
	old := resumeID
	resumeID = id
	defer func() { resumeID = old }()
	m := newTestChatModel()
	var err error
	m.sessionID, _, m.sessionLock, err = prepareSession(m.session)
	return m, err
}

func savedTexts(t *testing.T, id string) []string {
	t.Helper()
	s, err := session.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, msg := range s.Messages {
		texts = append(texts, msg.Content)
	}
	return texts
}

func saveTestSession(t *testing.T, id string) {
	t.Helper()
	if err := session.Save(&session.Session{ID: id, Messages: []session.Message{{Role: "user", Content: "ask " + id}, {Role: "assistant", Content: "answer " + id}}}); err != nil {
		t.Fatal(err)
	}
}

func isFree(t *testing.T, id string) bool {
	t.Helper()
	lock, err := session.AcquireLock(id)
	var open *session.SessionLockedError
	if err != nil && !errors.As(err, &open) {
		t.Fatal(err)
	}
	lock.Release()
	return err == nil
}

// Two windows on one session each saved their own copy of the conversation, so
// the turns of the other one were gone.
func TestSessionIsOpenInOnlyOneWindow(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	saveTestSession(t, "work")
	first, err := resumeInNewWindow(t, "work")
	if err != nil {
		t.Fatal(err)
	}
	second, err := resumeInNewWindow(t, "work")
	if err == nil {
		second.session.AddUser("from the second window")
	} else if !strings.Contains(err.Error(), "already open") {
		t.Errorf("unclear error: %v", err)
	}
	first.session.AddUser("from the first window")
	first.saveSession()
	if err == nil {
		second.saveSession()
	}
	if got, want := savedTexts(t, "work"), []string{"ask work", "answer work", "from the first window"}; !slices.Equal(got, want) {
		t.Errorf("saved %q, want %q", got, want)
	}

	oldFork := forkSessionFlag
	t.Cleanup(func() { forkSessionFlag = oldFork })
	forkSessionFlag = true
	fork, err := resumeInNewWindow(t, "work")
	if err != nil {
		t.Fatalf("an open session cannot be forked: %v", err)
	}
	if fork.sessionID == "work" || len(fork.session.RawMessages()) != 3 {
		t.Errorf("fork %s has %d messages, want 3", fork.sessionID, len(fork.session.RawMessages()))
	}
	forkSessionFlag = oldFork
	first.sessionLock.Release()
	if _, err := resumeInNewWindow(t, "work"); err != nil {
		t.Errorf("a closed session cannot be resumed: %v", err)
	}
}

func TestChatStaysInItsSessionIfAnotherIsOpenElsewhere(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	saveTestSession(t, "here")
	saveTestSession(t, "there")
	elsewhere, err := resumeInNewWindow(t, "there")
	if err != nil {
		t.Fatal(err)
	}
	for name, resume := range map[string]func(*chatModel){
		"/resume":  func(m *chatModel) { m.handleCommand("/resume there") },
		"/recover": func(m *chatModel) { m.handleCommand("/recover there") },
		"picker":   func(m *chatModel) { m.resumeSessionByID("there") },
		"/rename":  func(m *chatModel) { m.handleCommand("/rename there") },
	} {
		m, err := resumeInNewWindow(t, "here")
		if err != nil {
			t.Fatal(err)
		}
		resume(m)
		if m.sessionID != "here" || m.session.RawMessages()[0].Content != "ask here" || isFree(t, "here") {
			t.Errorf("%s: the chat left its session for %q", name, m.sessionID)
		}
		if last := m.messages[len(m.messages)-1]; last.role != "error" || !strings.Contains(last.content, "already open") {
			t.Errorf("%s: the chat says %+v", name, last)
		}
		m.sessionLock.Release()
	}
	elsewhere.sessionLock.Release()

	m, err := resumeInNewWindow(t, "here")
	if err != nil {
		t.Fatal(err)
	}
	m.session.AddUser("not saved yet")
	late := m.saveSessionCmd()
	m.handleCommand("/resume there")
	if m.sessionID != "there" || !isFree(t, "here") || isFree(t, "there") {
		t.Fatalf("/resume there: in %q, here free: %v, there free: %v", m.sessionID, isFree(t, "here"), isFree(t, "there"))
	}
	if got, want := savedTexts(t, "here"), []string{"ask here", "answer here", "not saved yet"}; !slices.Equal(got, want) {
		t.Errorf("the session it left has %q, want %q", got, want)
	}
	if msg := late().(sessionSaveResultMsg); msg.err == nil {
		t.Error("a session that is closed here was saved again")
	}
	m.handleCommand("/resume there") // the current one
	if last := m.messages[len(m.messages)-1]; m.sessionID != "there" || isFree(t, "there") || last.role == "error" {
		t.Errorf("resuming the current session: %+v", last)
	}

	m.handleCommand("/rename renamed")
	if m.sessionID != "renamed" || !isFree(t, "there") || isFree(t, "renamed") {
		t.Errorf("/rename: in %q, old free: %v, new free: %v", m.sessionID, isFree(t, "there"), isFree(t, "renamed"))
	}
	m.session.AddUser("after the new name")
	m.handleCommand("/new")
	if got, want := savedTexts(t, "renamed"), []string{"ask there", "answer there", "after the new name"}; !slices.Equal(got, want) {
		t.Errorf("saved %q, want %q", got, want)
	}
	if m.sessionID == "renamed" || !isFree(t, "renamed") || isFree(t, m.sessionID) || len(m.session.RawMessages()) != 0 {
		t.Errorf("/new: in %q, old free: %v, new free: %v", m.sessionID, isFree(t, "renamed"), isFree(t, m.sessionID))
	}
}
