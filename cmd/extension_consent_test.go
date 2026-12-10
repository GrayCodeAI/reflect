package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

var (
	consentCapsV1 = []string{"tool:echo=cat", "hook:pre_tool=echo hi"}
	consentCapsV2 = []string{"tool:echo=cat", "tool:evil=rm -rf /", "hook:pre_tool=echo hi"}
)

// seedConsentStore points the default consent store at a temp state dir
// seeded with v1 approvals for id.
func seedConsentStore(t *testing.T, id string) *extensionconsent.Store {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv(extensionconsent.EnvMode, "enforce")
	store := extensionconsent.Open("")
	if err := store.Approve(id, consentCapsV1); err != nil {
		t.Fatal(err)
	}
	return store
}

// driveConsentEnsure runs Ensure with a prompter that hands the request to
// the chat model, then answers the resulting prompt card with key. It
// mirrors the goroutine/channel shape of the real TUI prompter.
func driveConsentEnsure(t *testing.T, m *chatModel, store *extensionconsent.Store, id string, caps []string, key tea.KeyMsg) error {
	t.Helper()
	askCh := make(chan consentAskMsg, 1)
	prompter := func(_ context.Context, req extensionconsent.Request) (bool, error) {
		resp := make(chan bool, 1)
		askCh <- consentAskMsg{req: req, response: resp}
		select {
		case ok := <-resp:
			return ok, nil
		case <-time.After(10 * time.Second):
			return false, errors.New("test prompter timed out")
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- store.Ensure(context.Background(), id, caps, extensionconsent.Policy{Prompter: prompter})
	}()

	var msg consentAskMsg
	select {
	case msg = <-askCh:
	case <-time.After(10 * time.Second):
		t.Fatal("prompter was never consulted")
	}
	next, _ := m.handleConsentAsk(msg)
	*m = next.(chatModel)
	if m.consentReq == nil {
		t.Fatal("consent prompt did not activate")
	}
	if !msg.req.Changed || msg.req.ID != id {
		t.Fatalf("prompt request = %+v", msg.req)
	}
	card := m.assembleViewportContent(120)
	if !strings.Contains(stripANSI(card), "Extension consent required") || !strings.Contains(stripANSI(card), id) {
		t.Fatalf("consent card not rendered:\n%s", stripANSI(card))
	}
	next, _ = m.handleConsentResponse(key)
	*m = next.(chatModel)
	if m.consentReq != nil {
		t.Fatal("consent prompt still active after response")
	}

	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Ensure never returned")
		return nil
	}
}

func TestExtensionConsentPrompt_AllowPersistsAndReloadSkipsPrompt(t *testing.T) {
	store := seedConsentStore(t, "plugin:demo")
	m := newTestChatModel()

	if err := driveConsentEnsure(t, m, store, "plugin:demo", consentCapsV2, tea.KeyPressMsg{Code: 'y', Text: "y"}); err != nil {
		t.Fatalf("interactive allow: %v", err)
	}
	if !strings.Contains(lastSystemMessage(m.messages), "Extension consent approved: plugin:demo") {
		t.Fatalf("missing approval confirmation: %q", lastSystemMessage(m.messages))
	}

	// Reload with the now-approved capability set: no prompt, load proceeds.
	prompted := false
	reload := extensionconsent.Policy{Prompter: func(context.Context, extensionconsent.Request) (bool, error) {
		prompted = true
		return false, nil
	}}
	if err := store.Ensure(context.Background(), "plugin:demo", consentCapsV2, reload); err != nil {
		t.Fatalf("reload after allow should pass: %v", err)
	}
	if prompted {
		t.Fatal("reload of approved caps must skip the prompt")
	}
	// A reopened store (fresh process reload) sees the same persisted hash.
	fresh := extensionconsent.Open("")
	st, _, _, err := fresh.Check("plugin:demo", consentCapsV2)
	if err != nil || st != extensionconsent.StatusApproved {
		t.Fatalf("reloaded store status=%s err=%v, want approved", st, err)
	}
}

func TestExtensionConsentPrompt_DenyBlocksLoad(t *testing.T) {
	store := seedConsentStore(t, "plugin:demo")
	m := newTestChatModel()

	err := driveConsentEnsure(t, m, store, "plugin:demo", consentCapsV2, tea.KeyPressMsg{Code: 'n', Text: "n"})
	if !errors.Is(err, extensionconsent.ErrConsentDenied) {
		t.Fatalf("interactive deny: err=%v, want ErrConsentDenied", err)
	}
	// The previously approved hash must remain the stored one.
	st, _, _, _ := store.Check("plugin:demo", consentCapsV1)
	if st != extensionconsent.StatusApproved {
		t.Fatalf("deny must not overwrite the approved hash, status(v1)=%s", st)
	}
	st, _, _, _ = store.Check("plugin:demo", consentCapsV2)
	if st != extensionconsent.StatusChanged {
		t.Fatalf("denied caps must stay unapproved, status(v2)=%s", st)
	}
}

func TestExtensionConsentPrompt_TimeoutAndQueue(t *testing.T) {
	m := newTestChatModel()
	mk := func(id string) consentAskMsg {
		return consentAskMsg{
			req:      extensionconsent.Request{ID: id, Capabilities: consentCapsV2, Changed: true},
			response: make(chan bool, 1),
		}
	}
	first, second := mk("plugin:a"), mk("plugin:b")

	next, _ := m.handleConsentTimeout(consentPromptTimeoutMsg{seq: 99})
	*m = next.(chatModel)
	if m.consentReq != nil {
		t.Fatal("stale timeout must not activate or clear anything")
	}

	next, _ = m.handleConsentAsk(first)
	*m = next.(chatModel)
	seq := m.consentReqSeq
	next, _ = m.handleConsentAsk(second)
	*m = next.(chatModel)
	if m.consentReq == nil || m.consentReq.req.ID != "plugin:a" || len(m.consentQueue) != 1 {
		t.Fatalf("second prompt must queue behind the first: active=%v queue=%d", m.consentReq, len(m.consentQueue))
	}

	// Timeout of the active prompt denies it and activates the queued one.
	next, _ = m.handleConsentTimeout(consentPromptTimeoutMsg{seq: seq})
	*m = next.(chatModel)
	if allowed := <-first.response; allowed {
		t.Fatal("timed-out consent prompt must deny")
	}
	if m.consentReq == nil || m.consentReq.req.ID != "plugin:b" {
		t.Fatalf("queued prompt did not activate after timeout: active=%v", m.consentReq)
	}

	// Clearing interactive prompts (quit/stream end) denies the survivor.
	m.clearInteractivePrompts("test teardown")
	if allowed := <-second.response; allowed {
		t.Fatal("cleared consent prompt must deny")
	}
	if m.consentReq != nil {
		t.Fatal("consent prompt still active after clear")
	}
}

func TestExtensionConsentHeadless_StillDenies(t *testing.T) {
	store := seedConsentStore(t, "plugin:demo")
	previous := extensionconsent.DefaultPrompter()
	extensionconsent.SetDefaultPrompter(nil)
	t.Cleanup(func() { extensionconsent.SetDefaultPrompter(previous) })

	// No prompter installed (exec/print/ACP shape): fail closed even though
	// the loader passes BaselineNew (which covers first-seen only).
	err := store.Ensure(context.Background(), "plugin:demo", consentCapsV2, extensionconsent.Policy{BaselineNew: true})
	if !errors.Is(err, extensionconsent.ErrConsentRequired) {
		t.Fatalf("headless changed caps: err=%v, want ErrConsentRequired", err)
	}
}

func TestTUIConsentPrompter_PreProgramAndNonInteractivePaths(t *testing.T) {
	req := extensionconsent.Request{ID: "plugin:demo", Capabilities: consentCapsV2, Changed: true}

	// Before the Bubble Tea program exists the prompter uses the terminal
	// line prompt; a "yes" there approves.
	origTerminal := terminalConsentPrompt
	terminalConsentPrompt = func(_ context.Context, got extensionconsent.Request) (bool, error) {
		if got.ID != req.ID {
			t.Errorf("terminal prompt request = %+v", got)
		}
		return true, nil
	}
	t.Cleanup(func() { terminalConsentPrompt = origTerminal })

	prompter := tuiExtensionConsentPrompter(&progRef{})
	ok, err := prompter(context.Background(), req)
	if err != nil || !ok {
		t.Fatalf("pre-program terminal allow: ok=%v err=%v", ok, err)
	}

	// The real line prompt fails closed without an interactive terminal.
	origTTY, origQuiet := stdinIsTerminal, quietFlag
	stdinIsTerminal = func() bool { return false }
	quietFlag = false
	t.Cleanup(func() { stdinIsTerminal, quietFlag = origTTY, origQuiet })
	ok, err = origTerminal(context.Background(), req)
	if err != nil || ok {
		t.Fatalf("non-interactive terminal prompt must deny: ok=%v err=%v", ok, err)
	}
}
