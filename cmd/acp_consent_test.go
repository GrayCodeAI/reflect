package cmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/acp"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

// The ACP host installs its extension-consent prompter only for the Serve
// lifetime: while serving, a changed capability set prompts via
// session/request_permission; before/after, the previous default is in
// force, so non-ACP modes (exec/print/daemon) stay fail-closed and the TUI
// install path (installTUIExtensionConsentPrompter) is untouched.
func TestACPConsentPrompterLifetimeRestoresDefault(t *testing.T) {
	previous := extensionconsent.DefaultPrompter()
	extensionconsent.SetDefaultPrompter(nil)
	t.Cleanup(func() { extensionconsent.SetDefaultPrompter(previous) })

	srv := acp.NewWorkspaceServer(func(string) (*engine.Session, error) {
		return nil, errors.New("factory unused: empty input never builds a session")
	})
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), r, &strings.Builder{}) }()

	deadline := time.Now().Add(2 * time.Second)
	for extensionconsent.DefaultPrompter() == nil {
		if time.Now().After(deadline) {
			t.Fatal("consent prompter not installed while ACP server is serving")
		}
		time.Sleep(5 * time.Millisecond)
	}

	_ = w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve on EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after EOF")
	}
	_ = r.Close()

	if got := extensionconsent.DefaultPrompter(); got != nil {
		t.Fatal("consent prompter not restored to the previous (nil) default after Serve exited")
	}
}
