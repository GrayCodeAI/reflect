package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/ambiguity"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestSessionAmbiguityGuardAndCAPAMemoryInjection(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())

	sess := NewSessionWithClient(NewMockClientForTest(), "test", "mock-model", "base system", tool.NewRegistry(), false)
	sess.SetWorkingDir(t.TempDir())
	sess.PermSvc().SetAskUserFn(func(string) (string, error) { return "OAuth2", nil })

	// 1. Underspecified interactive prompt injects pre-flight ambiguity guard.
	sess.AddUser("Build an auth dashboard")
	opts := sess.buildTurnOptions(turnContext{
		ctx:         context.Background(),
		activeModel: "mock-model",
		lastUserMsg: "Build an auth dashboard",
	})
	if !strings.Contains(opts.System, "<preflight_ambiguity_guard") {
		t.Fatalf("expected preflight_ambiguity_guard in opts.System, got:\n%s", opts.System)
	}

	// 2. Follow-up tool/assistant round must NOT re-trigger preflight guard.
	sess.AddAssistant("Asking clarifying questions.")
	optsFollowup := sess.buildTurnOptions(turnContext{
		ctx:         context.Background(),
		activeModel: "mock-model",
		lastUserMsg: "Build an auth dashboard",
	})
	if strings.Contains(optsFollowup.System, "<preflight_ambiguity_guard") {
		t.Fatalf("did not expect preflight guard after assistant turn started, got:\n%s", optsFollowup.System)
	}

	// 3. Settled CAPA preferences inject <capa_clarification_memory> and
	// suppress duplicate ambiguity pause on fresh user turns.
	var stored []ambiguity.ResolvedPreference
	sess.SetClarificationRecorder(func(question, answer, decision string) {
		stored = append(stored, ambiguity.ResolvedPreference{
			Question: question,
			Answer:   answer,
			Decision: decision,
			Topic:    decision,
			Keywords: []string{"auth", "dashboard", "frontend"},
		})
	})
	sess.SetClarificationProvider(func() []ambiguity.ResolvedPreference {
		return stored
	})
	sess.RecordClarification("Which auth + UI stack should the dashboard use?", "OAuth2 + Tailwind", "authentication ui_framework")

	sess2 := NewSessionWithClient(NewMockClientForTest(), "test", "mock-model", "base system", tool.NewRegistry(), false)
	sess2.SetWorkingDir(t.TempDir())
	sess2.PermSvc().SetAskUserFn(func(string) (string, error) { return "", nil })
	sess2.SetClarificationProvider(func() []ambiguity.ResolvedPreference { return stored })
	sess2.AddUser("Build an auth dashboard frontend")

	optsSettled := sess2.buildTurnOptions(turnContext{
		ctx:         context.Background(),
		activeModel: "mock-model",
		lastUserMsg: "Build an auth dashboard frontend",
	})
	if !strings.Contains(optsSettled.System, "<capa_clarification_memory>") || !strings.Contains(optsSettled.System, "OAuth2 + Tailwind") {
		t.Fatalf("expected CAPA memory block in opts.System, got:\n%s", optsSettled.System)
	}
	if strings.Contains(optsSettled.System, "<preflight_ambiguity_guard") {
		t.Fatalf("expected CAPA memory to suppress ambiguity guard, got:\n%s", optsSettled.System)
	}
}
