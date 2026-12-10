package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

// Extension-consent prompts during ACP session builds.
//
// Extension loaders (plugin components, file hooks, settings MCP servers)
// reach the extensionconsent gate from inside the session factory with a
// background context that carries no session identity, and the gate consults
// the process-wide default prompter (extensionconsent.SetDefaultPrompter).
// The TUI installs one for the chat lifetime; this server installs one for
// the Serve lifetime that bridges the decision onto the same
// session/request_permission machinery used for tool permissions, so a
// capability-hash change detected while an editor session is being built
// asks the editor instead of silently withholding the extension.
//
// Session attribution: handlers set the server's pending consent session ID
// around the synchronous buildSession call (see buildSessionForConsent) and
// clear it on return. Request dispatch is sequential in Serve, so the
// pending ID is unambiguous for build-time loads. Consent triggered outside
// a build window (no pending ID — e.g. a prompt-time lazy load, which the
// process-global prompter cannot attribute to a session) fails closed.

// defaultExtensionConsentTimeout bounds one consent prompt, at parity with
// the 5-minute tool-permission prompt (requestPermissionOutcome).
const defaultExtensionConsentTimeout = 5 * time.Minute

// maxConsentPromptCaps bounds how many capability lines a consent request
// lists in rawInput, mirroring the TUI card's bound.
const maxConsentPromptCaps = 50

// extensionConsentPrompter returns the consent prompter bound to this
// server. It is installed process-wide only while Serve runs.
func (s *Server) extensionConsentPrompter() extensionconsent.Prompter {
	return func(ctx context.Context, req extensionconsent.Request) (bool, error) {
		return s.promptExtensionConsent(ctx, req)
	}
}

// promptExtensionConsent asks the ACP client to approve a new/changed
// extension capability set. Allow maps to extensionconsent.Ensure
// persisting the new hash; reject (and every failure path) withholds the
// extension for this load with the stored hash unchanged.
//
// Fail-closed cases, all returning deny: server not serving, no writer,
// disconnected transport, no pending session ID, cancelled context (ctx
// error returned, which Ensure wraps as denied), RPC error, cancelled or
// malformed outcome, and timeout.
func (s *Server) promptExtensionConsent(ctx context.Context, req extensionconsent.Request) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s == nil || !s.serving.Load() || s.w == nil {
		return false, nil
	}
	select {
	case <-s.disconnected:
		return false, nil
	default:
	}
	sessionID := s.pendingConsentSession()
	if sessionID == "" {
		return false, nil
	}
	timeout := s.consentTimeout
	if timeout <= 0 {
		timeout = defaultExtensionConsentTimeout
	}
	resp, ok := s.callContext(ctx, "session/request_permission",
		extensionConsentRequestParams(sessionID, req), timeout)
	if !ok {
		return false, nil
	}
	return extensionConsentAllowed(resp), nil
}

// beginConsentBuild marks id as the session whose synchronous build may
// trigger consent prompts, returning the function that restores the
// previous pending ID. Nested builds restore rather than clear.
func (s *Server) beginConsentBuild(id string) func() {
	s.consentMu.Lock()
	prev := s.pendingConsentSessionID
	s.pendingConsentSessionID = id
	s.consentMu.Unlock()
	return func() {
		s.consentMu.Lock()
		s.pendingConsentSessionID = prev
		s.consentMu.Unlock()
	}
}

func (s *Server) pendingConsentSession() string {
	s.consentMu.Lock()
	defer s.consentMu.Unlock()
	return s.pendingConsentSessionID
}

// extensionConsentRequestParams builds the session/request_permission
// params for one consent decision. The shape mirrors
// permissionRequestParams (spec toolCall/options plus reflect-extension
// toolName/identity fields), but the options are only allow_once and
// reject_once: allowance is persisted by Ensure itself, so there is no
// *_always variant to offer — reject_once withholds this load and the next
// session prompts again against the unchanged stored hash.
func extensionConsentRequestParams(sessionID string, req extensionconsent.Request) map[string]any {
	raw := map[string]any{
		"extensionId":  req.ID,
		"changed":      req.Changed,
		"capabilities": clippedConsentCapabilities(req.Capabilities),
		"currentHash":  req.CurrentHash,
		"storedHash":   req.StoredHash,
	}
	if len(req.Capabilities) > maxConsentPromptCaps {
		raw["capabilitiesTruncated"] = len(req.Capabilities) - maxConsentPromptCaps
	}
	return map[string]any{
		"sessionId": sessionID,
		"toolName":  "extension-consent",
		"identity":  req.ID,
		"toolCall": map[string]any{
			"toolCallId": "extension-consent:" + shortConsentHash(req.CurrentHash),
			"title":      extensionConsentTitle(req),
			"kind":       "other",
			"status":     "pending",
			"rawInput":   raw,
		},
		"options": []any{
			map[string]any{"optionId": "allow", "name": "Approve capabilities", "kind": "allow_once"},
			map[string]any{"optionId": "reject", "name": "Reject (withhold extension)", "kind": "reject_once"},
		},
	}
}

// extensionConsentAllowed reports whether a session/request_permission
// response approves the consent request. It accepts the offered "allow"
// option id and, defensively, clients that echo the kind ("allow_once") as
// the id. Cancelled outcomes, RPC errors, and malformed results deny.
func extensionConsentAllowed(resp rpcMessage) bool {
	if resp.Error != nil || resp.Result == nil {
		return false
	}
	var pr permissionResult
	if err := json.Unmarshal(resp.Result, &pr); err != nil {
		return false
	}
	if pr.Outcome.Outcome != "selected" {
		return false
	}
	switch pr.Outcome.OptionID {
	case "allow", "allow_once":
		return true
	default:
		return false
	}
}

func extensionConsentTitle(req extensionconsent.Request) string {
	var b strings.Builder
	if req.Changed {
		fmt.Fprintf(&b, "Extension %s changed capabilities since your last approval", req.ID)
	} else {
		fmt.Fprintf(&b, "Extension %s has new capabilities awaiting approval", req.ID)
	}
	if req.StoredHash != "" {
		fmt.Fprintf(&b, " (%s → %s)", shortConsentHash(req.StoredHash), shortConsentHash(req.CurrentHash))
	} else {
		fmt.Fprintf(&b, " (now %s)", shortConsentHash(req.CurrentHash))
	}
	return clipConsentText(b.String(), 200)
}

func clippedConsentCapabilities(caps []string) []string {
	if len(caps) > maxConsentPromptCaps {
		caps = caps[:maxConsentPromptCaps]
	}
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, clipConsentText(c, 100))
	}
	return out
}

// clipConsentText flattens untrusted display text to one bounded,
// terminal-safe line (extension IDs and capability strings come from
// extension manifests). Mirrors the TUI card's clipConsentLine bound.
func clipConsentText(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes-3]) + "..."
	}
	return s
}

func shortConsentHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12] + "…"
	}
	return hash
}
