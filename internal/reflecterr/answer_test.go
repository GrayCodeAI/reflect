package reflecterr

import (
	"errors"
	"testing"
)

// The number in "(HTTP 400)" is the status. Request ids and the words of a
// provider can have others in them, and a script goes by the exit code.
func TestTheClassOfAProvidersAnswer(t *testing.T) {
	const router = `deployment router: all deployments failed for "openai/gpt-4o": `
	for text, want := range map[string]struct {
		code         int
		reason, hint string
	}{
		"relay: openai stream failed (HTTP 400) [request_id=req_4290a]: invalid_request_error: 'temperature' must be at most 500": {
			ExitGeneral, "openai: invalid_request_error: 'temperature' must be at most 500 (HTTP 400, request req_4290a)", "",
		},
		"relay: openai chat failed (HTTP 400) [request_id=req_401]: tools.0.name: 'mcp__x.y' failed the policy": {
			ExitGeneral, "openai: tools.0.name: 'mcp__x.y' failed the policy (HTTP 400, request req_401)", "",
		},
		"relay: anthropic stream failed (HTTP 401) [request_id=req_1]: unauthorized — the API key is missing, invalid, or expired — invalid x-api-key": {
			ExitAuth, "anthropic: unauthorized — the API key is missing, invalid, or expired — invalid x-api-key (HTTP 401, request req_1)", "Save a new key with: reflect login anthropic",
		},
		"relay: gemini chat failed (HTTP 400): API key not valid. Please pass a valid API key.": {
			ExitAuth, "gemini: API key not valid. Please pass a valid API key. (HTTP 400)", "Save a new key with: reflect login gemini",
		},
		router + "relay: openai request failed: relay: 127.0.0.1:39329 request failed (HTTP 429) [request_id=req_2]: max retries (3) exceeded: rate limited — slow down or check the provider's quota — Slow down": {
			ExitRateLimit, "openai: rate limited — slow down or check the provider's quota — Slow down (HTTP 429, request req_2)", "Wait a moment, or choose another model.",
		},
		router + "relay: openai stream failed (HTTP 429): billing/quota problem — insufficient_quota: You exceeded your current quota": {
			ExitRateLimit, "openai: billing/quota problem — insufficient_quota: You exceeded your current quota (HTTP 429)", "Add credits with the provider, or choose another model.",
		},
		router + "relay: openrouter stream failed (HTTP 402) [request_id=x]: Pay first": {
			ExitRateLimit, "openrouter: Pay first (HTTP 402, request x)", "Add credits with the provider, or choose another model.",
		},
		"relay: openai stream failed (HTTP 404) [request_id=x]: model not found — check the model id — The model `m` does not exist": {
			ExitNotFound, "openai: model not found — check the model id — The model `m` does not exist (HTTP 404, request x)", "List the models with: reflect models list",
		},
		`deployment router: model "nonsense" is not in catalog`: {
			ExitNotFound, `model "nonsense" is not in catalog`, "List the models with: reflect models list",
		},
		"relay: openai stream failed (HTTP 400): context_length_exceeded: 200000 tokens": {
			ExitContextLimit, "openai: context_length_exceeded: 200000 tokens (HTTP 400)", "Shorten the prompt, or start a new session.",
		},
		"relay: openai stream failed (HTTP 413) [request_id=x]: Request too large": {
			ExitContextLimit, "openai: Request too large (HTTP 413, request x)", "Shorten the prompt, or start a new session.",
		},
		router + "relay: anthropic stream failed (HTTP 529) [request_id=req_429]: overloaded_error: Overloaded": {
			ExitNetwork, "anthropic: overloaded_error: Overloaded (HTTP 529, request req_429)", tryLater,
		},
		router + "relay: openai stream failed (HTTP 500) [request_id=x]: authentication service is down": {
			ExitNetwork, "openai: authentication service is down (HTTP 500, request x)", tryLater,
		},
		`relay: ollama stream request failed: Post "http://127.0.0.1:11434/v1/chat/completions": dial tcp 127.0.0.1:11434: connect: connection refused`: {
			ExitNetwork, `ollama: Post "http://127.0.0.1:11434/v1/chat/completions": dial tcp 127.0.0.1:11434: connect: connection refused`, "Start it with: ollama serve",
		},
		"relay: openai stream failed: relay: 127.0.0.1:43915: max retries (3) exceeded: HTTP 429": {
			ExitRateLimit, "openai: no reason given (HTTP 429)", "Wait a moment, or choose another model.",
		},
		"relay: openai stream failed (HTTP 503)": {ExitNetwork, "openai: no reason given (HTTP 503)", tryLater},
		`relay engine: model "openai/gpt-instruct" does not satisfy requested capabilities: tools`: {
			ExitConfig, `relay engine: model "openai/gpt-instruct" does not satisfy requested capabilities: tools`, "Reflect needs a model that can use tools, and one that sees images if you attach any. List the models with: reflect models list",
		},
		"no model is selected":              {ExitConfig, "no model is selected", "Name one with --model. To set up a provider and choose its model, run: reflect setup"},
		"relay: messages must not be empty": {ExitGeneral, "relay: messages must not be empty", ""},
		"incomplete: time budget exhausted": {ExitTimeout, "incomplete: time budget exhausted", ""},
		"exit status 429":                   {ExitRateLimit, "exit status 429", "Wait a moment, or choose another model."},
		"run 4290 of 5001 failed":           {ExitGeneral, "run 4290 of 5001 failed", ""},
	} {
		reason := Reason(text)
		if reason != want.reason {
			t.Errorf("%s\n got %s\nwant %s", text, reason, want.reason)
		}
		// Hosts get the reason, so it has to say as much as the text of Relay.
		for how, err := range map[string]error{"raw": errors.New(text), "told": errors.New(reason)} {
			got := ClassifyError(err)
			if got.ExitCode != want.code || got.Hint != want.hint {
				t.Errorf("%s (%s): code %d and hint %q, want %d and %q", text, how, got.ExitCode, got.Hint, want.code, want.hint)
			}
		}
		if again := Reason(reason); again != reason {
			t.Errorf("Reason changes its own text %q to %q", reason, again)
		}
	}
}
