package engine

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestLifecycleHookPromptAndClose(t *testing.T) {
	sess := NewSession("fake", "fake-model", "sys", tool.NewRegistry())
	var events []string
	sess.SetLifecycleHook(func(event string) { events = append(events, event) })
	sess.AddUser("hello")
	sess.Close()
	sess.Close() // idempotent
	if len(events) != 2 || events[0] != "prompt" || events[1] != "session_end" {
		t.Fatalf("events = %v, want [prompt session_end]", events)
	}
}

func TestLifecycleHookNilSafe(t *testing.T) {
	sess := NewSession("fake", "fake-model", "sys", tool.NewRegistry())
	sess.AddUser("hello") // no hook: must not panic
	sess.Close()
}
