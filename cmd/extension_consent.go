package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

// maxConsentPromptCaps bounds how many capability lines a consent prompt
// lists; longer sets are summarized so the prompt card stays readable.
const maxConsentPromptCaps = 20

// installTUIExtensionConsentPrompter installs the interactive extension
// consent prompter for the lifetime of an interactive TUI session and
// returns a cleanup that clears it. exec/print/daemon paths never install
// a prompter, so their consent gate keeps failing closed (see
// extensionconsent.Ensure); the ACP host installs its own for its serving
// lifetime, bridging to session/request_permission (internal/acp).
func installTUIExtensionConsentPrompter(ref *progRef) func() {
	extensionconsent.SetDefaultPrompter(tuiExtensionConsentPrompter(ref))
	return func() { extensionconsent.SetDefaultPrompter(nil) }
}

// tuiExtensionConsentPrompter adapts the Bubble Tea consent prompt card
// (chat_update_prompts.go) to extensionconsent.Prompter. While the program
// is running, the decision is collected through the card so it serializes
// with permission/approval prompts. Extension loaders also run during
// startup — before the program exists (tool registry, plugin/hook mount
// in newChatModelWithRegistry) — so until the program starts the prompter
// falls back to a terminal line prompt; the user still answers exactly
// once and the answer is persisted the same way.
func tuiExtensionConsentPrompter(ref *progRef) extensionconsent.Prompter {
	return func(ctx context.Context, req extensionconsent.Request) (bool, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		if ref != nil && ref.program() != nil {
			response := make(chan bool, 1)
			ref.Send(consentAskMsg{req: req, response: response})
			select {
			case ok := <-response:
				return ok, nil
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(interactivePromptTimeout):
				return false, nil
			}
		}
		// Pre-program fallback: bound the line prompt with the same
		// interactivePromptTimeout the TUI card uses, so an unattended
		// terminal denies (fail-closed) instead of hanging startup
		// forever. The caller's own deadline/cancellation still wins
		// through context.WithTimeout parenting.
		promptCtx, cancel := context.WithTimeout(ctx, interactivePromptTimeout)
		defer cancel()
		return terminalConsentPrompt(promptCtx, req)
	}
}

// terminalConsentPrompt is the pre-TUI line prompt. It fails closed when
// the session cannot prompt (quiet, piped stdin, no TTY), mirroring
// confirmDestructive. It is a var so tests can stub the terminal.
var terminalConsentPrompt = func(ctx context.Context, req extensionconsent.Request) (bool, error) {
	if !CanPrompt() {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return promptConsentLine(ctx, req, openPromptInput())
}

// promptConsentLine runs one consent line prompt over an already-open
// input, honoring ctx via readLineCtx. A deadline expiry maps to
// (false, nil) — the TUI branch's timeout deny — while caller
// cancellation and IO errors propagate. Split from terminalConsentPrompt
// so tests can inject a fake promptInput.
func promptConsentLine(ctx context.Context, req extensionconsent.Request, input promptInput) (bool, error) {
	if input.close != nil {
		defer input.close()
	}
	answer, err := input.readLineCtx(ctx, formatConsentLinePrompt(req))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, nil
		}
		return false, err
	}
	return parseConfirm(answer), nil
}

// formatConsentLinePrompt renders the pre-TUI line prompt (stderr).
func formatConsentLinePrompt(req extensionconsent.Request) string {
	return "\n" + formatConsentRequest(req) + "\n[y] Approve and remember for this extension  [n] Deny (withheld this session)\nChoice (default deny): "
}

// formatConsentRequest summarizes a consent decision for both surfaces:
// what changed, the capability set being approved, and short hash prefixes
// so the user can tell a changed set from the previously approved one.
func formatConsentRequest(req extensionconsent.Request) string {
	var b strings.Builder
	if req.Changed {
		fmt.Fprintf(&b, "Extension %s changed capabilities since you last approved it:", req.ID)
	} else {
		fmt.Fprintf(&b, "Extension %s has no recorded approval yet:", req.ID)
	}
	if len(req.Capabilities) == 0 {
		b.WriteString("\n  (no capabilities declared)")
	}
	for i, line := range req.Capabilities {
		if i >= maxConsentPromptCaps {
			fmt.Fprintf(&b, "\n  … and %d more", len(req.Capabilities)-i)
			break
		}
		b.WriteString("\n  " + clipConsentLine(line))
	}
	if req.StoredHash != "" {
		fmt.Fprintf(&b, "\nPreviously approved: %s · Now: %s", shortConsentHash(req.StoredHash), shortConsentHash(req.CurrentHash))
	} else {
		fmt.Fprintf(&b, "\nNow: %s", shortConsentHash(req.CurrentHash))
	}
	return b.String()
}

func shortConsentHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12] + "…"
	}
	return hash
}

// clipConsentLine flattens a capability line to one bounded terminal-safe
// line. Capability strings come from extension manifests, so treat them as
// untrusted display text (no raw control sequences or newlines).
func clipConsentLine(line string) string {
	line = singleLineActivity(line)
	runes := []rune(line)
	if len(runes) > 100 {
		return string(runes[:97]) + "..."
	}
	return line
}
