package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func resolveEnginePlan(t *testing.T, extra []HarnessPlugin, bindings ...profile.Binding) profile.Plan {
	t.Helper()
	alternatives := HarnessAlternatives()
	for _, plugin := range extra {
		p, err := plugin.Provider()
		if err != nil {
			t.Fatal(err)
		}
		alternatives = append(alternatives, p)
	}
	plan, err := profile.Resolve(HarnessSlots(), alternatives, []profile.Layer{{Plugins: bindings}})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func runHarnessTurn(t *testing.T, s *Session, prompt string) string {
	t.Helper()
	s.AddUser(prompt)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ch, err := s.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var reply strings.Builder
	for ev := range ch {
		switch ev.Type {
		case "error", "tool_use", "tool_result":
			t.Errorf("unexpected event %s: %s", ev.Type, ev.Content)
		case "content":
			reply.WriteString(ev.Content)
		}
	}
	return reply.String()
}

func TestHarnessOfflineAndTransientInheritedByEvaluationChild(t *testing.T) {
	work, state := t.TempDir(), t.TempDir()
	parent := NewEvaluationSession(nil, "", "", "", tool.NewRegistry(), work, state, 128)
	p := resolveEnginePlan(t, nil, profile.Binding{ID: "model", Plugin: "model.offline"}, profile.Binding{ID: "journal", Plugin: "journal.transient"})
	if err := ApplyHarnessPlan(parent, p); err != nil {
		t.Fatal(err)
	}
	child := parent.SubSession("relay-model", "", nil)
	if child.evalStateDir != state || child.WorkingDir() != work || child.tools.inlineOutputLimit != 128 {
		t.Fatal("child lost evaluation trial scope")
	}
	for _, s := range []*Session{parent, child} {
		s.SetModel("relay-model")
		s.SetProvider("relay-provider")
		s.ReattachTransport(newMockClient(), "relay-provider", true)
		if s.Model() != "diagnostic" || s.Provider() != "offline" {
			t.Fatalf("host selection displaced plugin: %s/%s", s.Provider(), s.Model())
		}
		if got := runHarnessTurn(t, s, "Count this request."); !strings.Contains(got, "Reflect offline diagnostic") {
			t.Fatalf("unexpected reply %q", got)
		}
		if len(s.JournalWire()) != 0 || len(s.Journal().Snapshot()) < 2 || len(s.RawMessages()) < 2 {
			t.Fatal("transient export lost live journal or transcript")
		}
		if err := ApplyHarnessPlan(s, p); err == nil {
			t.Fatal("mounted a new profile after streaming began")
		}
	}
	if parent.Journal() == child.Journal() {
		t.Fatal("parent and child share a journal")
	}
}

func TestHarnessChatDriverRejectsUnsolicitedTools(t *testing.T) {
	read := &countedReadTool{}
	client := &conversationalStreamClient{resilienceBoundaryClient: &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: "unsolicited", Name: "Read", Arguments: map[string]any{"id": 1}}},
		{Type: "done", StopReason: "tool_use"},
	}}}}
	s := NewEvaluationSession(client, "test", "test-model", "", tool.NewRegistry(read), t.TempDir(), t.TempDir(), 128)
	p := resolveEnginePlan(t, nil, profile.Binding{ID: "loop", Plugin: "loop.chat"})
	if err := ApplyHarnessPlan(s, p); err != nil {
		t.Fatal(err)
	}
	if reply := runHarnessTurn(t, s, "Read main.go"); !strings.Contains(reply, "tool calls disabled") {
		t.Fatal(reply)
	}
	if len(client.options) != 1 || len(client.options[0].Tools) != 0 || client.options[0].ToolChoice != nil || read.max != 0 {
		t.Fatalf("chat driver offered or invoked tools: %v, max concurrency=%d", client.options, read.max)
	}
}

type rejectingJournal struct{ memoryJournal }

func (rejectingJournal) Restore([]eventlog.WireEvent) (*eventlog.Log, error) {
	return nil, errors.New("bad journal")
}

func TestHarnessNativeMountIsAtomic(t *testing.T) {
	custom := HarnessPlugin{Name: "loop.custom", Loop: func(_ context.Context, s *Session, ch chan<- StreamEvent) {
		ch <- StreamEvent{Type: "content", Content: s.Provider()}
	}}
	bad := HarnessPlugin{Name: "journal.bad", Journal: rejectingJournal{}}
	s := NewSessionWithClient(newMockClient(), "original", "test", "", nil, false)
	plugins := []HarnessPlugin{custom, bad}
	p := resolveEnginePlan(t, plugins, profile.Binding{ID: "loop", Plugin: custom.Name}, profile.Binding{ID: "model", Plugin: "model.offline"}, profile.Binding{ID: "journal", Plugin: bad.Name})
	initial := s.Journal()
	if err := ApplyHarnessPlan(s, p, plugins...); err == nil || !strings.Contains(err.Error(), "bad journal") {
		t.Fatalf("mount returned %v", err)
	}
	if s.Journal() != initial || s.Provider() != "original" {
		t.Fatal("failed mount modified session")
	}
	p = resolveEnginePlan(t, plugins, profile.Binding{ID: "loop", Plugin: custom.Name})
	if err := ApplyHarnessPlan(s, p, plugins...); err != nil {
		t.Fatal(err)
	}
	if reply := runHarnessTurn(t, s, "hello"); reply != "original" {
		t.Fatal(reply)
	}
}

func TestHarnessModelFactoryCalledOncePerSession(t *testing.T) {
	instances := 0
	plugin := HarnessPlugin{Name: "model.custom", Model: func(b ModelBinding) ModelBinding {
		instances++
		b.Client = newMockClient()
		b.Model = "native"
		b.Provider = "local"
		return b
	}}
	parent := NewSessionWithClient(nil, "", "", "", nil, false)
	p := resolveEnginePlan(t, []HarnessPlugin{plugin}, profile.Binding{ID: "model", Plugin: plugin.Name})
	if err := ApplyHarnessPlan(parent, p, plugin); err != nil {
		t.Fatal(err)
	}
	parent.SetModel("different")
	parent.SetProvider("other")
	parent.ReattachTransport(newMockClient(), "relay", true)
	child := parent.SubSession("requested", "", nil)
	if instances != 2 || parent.Model() != "native" || child.Model() != "native" || parent.ChatLLM().Client() == child.ChatLLM().Client() {
		t.Fatalf("mounts=%d parent=%q child=%q", instances, parent.Model(), child.Model())
	}
}

func TestFixedPromptAppliesToToolFreeTurnAndChild(t *testing.T) {
	s := NewSessionWithClient(newMockClient(), "test", "test", "workspace", nil, false)
	s.SetFixedSystemPrompt("operator instructions")
	child := s.SubSession("test", "child instructions", nil)
	for _, session := range []*Session{s, child} {
		options := session.buildTurnOptions(turnContext{ctx: t.Context(), smallTalk: true})
		if options.System != "operator instructions" || len(options.Tools) != 0 {
			t.Fatalf("small-talk options lost fixed prompt: %+v", options)
		}
	}
}

func TestRestoreConversationReplacesJournalForLegacyAndCurrentSessions(t *testing.T) {
	s := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "", nil, false)
	s.AddUser("old session")
	legacy := []types.RelayMessage{{Role: "user", Content: "legacy input"}, {Role: "assistant", Content: "legacy output"}}
	if err := s.RestoreConversation(legacy, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Persistence().Reconstructible(); err != nil {
		t.Fatal(err)
	}
	wire := s.JournalWire()
	s.AddUser("next session")
	if err := s.RestoreConversation(legacy, wire); err != nil {
		t.Fatal(err)
	}
	if err := s.Persistence().Reconstructible(); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreConversation(nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, e := range s.Journal().Snapshot() {
		if e.Type != eventlog.RequestHeader {
			t.Fatalf("new session inherited journal event %s", e.Type)
		}
	}
}
