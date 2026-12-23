package reflecterr

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ClassifiedError is what is known about a failure from its text.
type ClassifiedError struct {
	ExitCode int
	// Message is for the terminal interface. It names /commands.
	Message string
	// Hint says what helps someone who has a shell instead of /commands. It is
	// empty if that isn't known.
	Hint string
}

var (
	reRetryAfter = regexp.MustCompile(`(?i)retry[- ]?after[:\s]+(\d+)`)
	// looseStatus finds the status in errors that don't come from Relay.
	looseStatus = regexp.MustCompile(`\b(?:401|403|404|408|429|500|502|503|504)\b`)
)

const (
	tryLater   = "Try again later, or choose another model."
	unanswered = -1 // no status: the request didn't get that far
)

// providerKeys tell whose key an error is about.
var providerKeys = []struct {
	name  string
	words []string
}{
	{"Anthropic", []string{"anthropic_api_key", "anthropic api key", "x-api-key"}},
	{"OpenAI", []string{"openai_api_key", "openai api key", "openai key"}},
	{"Gemini", []string{"gemini_api_key", "google_api_key", "gemini api key"}},
	{"OpenRouter", []string{"openrouter_api_key", "openrouter api key"}},
	{"CanopyWave", []string{"canopywave_api_key", "canopywave api key"}},
	{"Z.AI", []string{"zai_payg_api_key", "zai_api_key"}},
	{"Z.AI Coding Plan", []string{"zai_coding_api_key"}},
	{"xAI (Grok)", []string{"xai_api_key", "xai api key"}},
	{"OpenCodeGo", []string{"opencodego_api_key", "opencodego api key"}},
	{"Kimi (Moonshot)", []string{"moonshot_api_key", "moonshot api key"}},
	{"Xiaomi (MiMo) Pay-as-you-go", []string{"xiaomi_mimo_payg_api_key", "xiaomi mimo payg"}},
	{"Xiaomi (MiMo) Token Plan", []string{"xiaomi_mimo_token_plan_api_key", "xiaomi mimo token plan"}},
	{"Xiaomi (MiMo)", []string{"xiaomi_mimo_api_key", "xiaomi mimo api key"}},
}

// ClassifyError finds the class of an error. The most telling signs come first.
// Exit codes and messages both come from here, so they never disagree.
func ClassifyError(err error) ClassifiedError {
	if err == nil {
		return ClassifiedError{ExitCode: ExitOK}
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	refusal := parseAnswer(msg)
	status := refusal.status
	if status == 0 {
		status, _ = strconv.Atoi(looseStatus.FindString(low))
	}
	says := func(words ...string) bool {
		return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(low, word) })
	}
	// is goes by the status. The words count if there is none, or one such as
	// 400 that leaves the reason to them.
	is := func(code int, words ...string) bool {
		if status == 401 || status == 403 || status == 404 || status == 429 || status >= 500 {
			return status == code
		}
		return status == code || says(words...)
	}
	login := "Save a new key with: reflect login " + cmp.Or(refusal.provider, "PROVIDER")

	// What a provider says about "mcp" or a "policy" is no failure over here.
	if refusal.status == 0 {
		switch {
		case says("ssh") && says("connection", "refused", "timeout", "auth", "handshake", "key exchange"):
			return ClassifiedError{ExitNetwork, "SSH connection failed. Check your SSH configuration, keys, and that the remote host is reachable.\n  Try: ssh -vv <host> to diagnose.", ""}
		case says("mcp") && says("not responding", "connection", "failed", "timeout", "refused"):
			return ClassifiedError{ExitToolFailure, "MCP server is not responding. Check that the server is running and accessible.\n  Use /mcp to see configured servers, or /doctor for diagnostics.", ""}
		case says("tool timeout", "tool_timeout") || says("tool") && says("timed out"):
			return ClassifiedError{ExitToolFailure, "A tool execution timed out. The command may be taking too long.\n  Try breaking the task into smaller steps.", ""}
		}
	}

	switch {
	case says("no model is selected"):
		return ClassifiedError{ExitConfig, "No model is selected. Pick one with /model.", "Name one with --model. To set up a provider and choose its model, run: reflect setup"}
	case says("does not satisfy requested capabilities"):
		return ClassifiedError{ExitConfig, "The model can't do what the request needs. Reflect works with models that can use tools, and that see images if you attach any.\n  Choose another with /model.", "Reflect needs a model that can use tools, and one that sees images if you attach any. List the models with: reflect models list"}
	case says("error_only_reasoning", "reasoning tokens but no answer", "reasoning but no answer"):
		return ClassifiedError{ExitGeneral, "The model produced internal reasoning but no reply.\n" +
			"  This often happens when thinking/reasoning consumes the whole token budget (LongCat defaults thinking on) or when OpenCode Go / MiniMax drops the answer after thinking.\n" +
			"  Try /model → toggle Think with t, switch model, or pick a non-reasoning model.", "Choose another model."}

	// ── Money ─────────────────────────────────────────────────────────────
	// These come with 402, 403 or 429. Neither a new key nor waiting helps.
	case is(402, "requires more credits", "can only afford", "payment required") || says("insufficient credits", "insufficient balance", "out of credits", "exceeded your current quota"):
		return ClassifiedError{ExitRateLimit, "Insufficient provider credits for this request.\n  Add credits at your provider dashboard, switch to a cheaper model with /model, or try again with a shorter prompt.", "Add credits with the provider, or choose another model."}
	// Some providers (e.g. Agnes AI) hold back the maximum cost of a request
	// first and refuse it if the balance is too low for that.
	case says("insufficient_user_quota", "insufficient_quota", "billing/quota problem", "预扣费", "pre-deduct"):
		return ClassifiedError{ExitRateLimit, "Request blocked by the provider's pre-deduction check: your account balance is too low to cover the maximum token cost of this request.\n  Top up your provider account, switch to a free/cheaper model with /model (e.g. agnes-2.5-flash), or try a shorter prompt.", "Add credits with the provider, or choose another model."}

	case is(429, "rate limit", "rate_limit", "too many requests"):
		wait := ""
		if match := reRetryAfter.FindStringSubmatch(msg); match != nil {
			wait = fmt.Sprintf(" Retry after %s seconds.", match[1])
		}
		return ClassifiedError{ExitRateLimit, "Rate limited by the API provider." + wait + " Wait a moment and try again, or switch providers with /config.", "Wait a moment, or choose another model."}
	}

	// ── Keys ──────────────────────────────────────────────────────────────
	if refusal.status == 0 {
		for _, key := range providerKeys {
			if says(key.words...) {
				return ClassifiedError{ExitAuth, key.name + " API key is missing or invalid. Run /config to save it in your OS credential store.", login}
			}
		}
	}
	switch {
	case is(401, "unauthorized", "invalid api key", "invalid_api_key", "api key not valid", "authentication"):
		return ClassifiedError{ExitAuth, "Authentication failed. Your API key may be invalid or expired.\n  Check with /env, or update it with /config.", login}
	case is(403, "forbidden", "access denied"):
		return ClassifiedError{ExitAuth, "Access denied by the API provider. Verify your API key has the required permissions.\n  You can save another key with /config.", login}

	// ── The request ───────────────────────────────────────────────────────
	case is(413, "context length", "context_length", "token limit", "too many tokens", "maximum context", "max_tokens exceeded", "max tokens exceeded", "context window", "prompt is too long"):
		return ClassifiedError{ExitContextLimit, "The conversation exceeds the model's context window.\n  Use /compact to summarize and free up space, or start a new session.", "Shorten the prompt, or start a new session."}
	case is(404, "model not found", "model_not_found", "unknown model", "invalid model", "does not exist", "is not in catalog") && (status != 404 || says("model")):
		return ClassifiedError{ExitNotFound, "Model not found.\n  Use /model to choose one from the list, or /config to change provider.", "List the models with: reflect models list"}

	// ── The way to the provider ───────────────────────────────────────────
	case is(unanswered, "network is unreachable", "network unreachable"):
		return ClassifiedError{ExitNetwork, "Network is unreachable. Check that you have an active internet connection.", "Check your internet connection."}
	case is(unanswered, "connection refused") && (refusal.provider == "ollama" || strings.HasPrefix(low, "ollama: ")):
		return ClassifiedError{ExitNetwork, "Ollama does not answer. Start it with: ollama serve", "Start it with: ollama serve"}
	case is(unanswered, "connection refused"):
		return ClassifiedError{ExitNetwork, "Connection refused. The API endpoint may be down, or a local proxy/firewall is blocking the connection.\n  If using Ollama, make sure it is running (ollama serve).", "Check that the server runs, and its address."}
	case is(unanswered, "no such host", "dns"):
		return ClassifiedError{ExitNetwork, "DNS resolution failed. Check your internet connection and DNS settings.", "Check your internet connection."}
	case is(unanswered, "connection reset", "broken pipe") || is(unanswered, "eof") && says("unexpected", "connection"):
		return ClassifiedError{ExitNetwork, "Connection was reset by the server. This may be a transient issue -- try again.", tryLater}
	case is(404, "not found"):
		return ClassifiedError{ExitNotFound, "Endpoint or resource not found. Check your model with /model or provider with /config.", ""}
	case is(504, "gateway timeout"):
		return ClassifiedError{ExitNetwork, "The API provider timed out (504). The request may have been too large -- try /compact.", tryLater}
	case is(502, "bad gateway") || is(503, "service unavailable") || is(529, "overloaded"):
		return ClassifiedError{ExitNetwork, "The API provider is temporarily unavailable" + inBrackets(status) + ". Try again shortly.", tryLater}
	case status >= 500 || says("internal server error"):
		return ClassifiedError{ExitNetwork, "The API provider returned a server error" + inBrackets(status) + ". Try again shortly.", tryLater}
	case is(408, "timeout", "timed out", "deadline exceeded", "context canceled"):
		return ClassifiedError{ExitTimeout, "Request timed out. Check your connection and try again, or use /compact to reduce context size.", tryLater}
	case refusal.status != 0:
		return ClassifiedError{ExitGeneral, "The API provider refused the request.", ""}
	}

	// ── This computer ─────────────────────────────────────────────────────
	switch {
	case says("time budget exhausted"):
		return ClassifiedError{ExitTimeout, msg, ""}
	case says("permission denied", "guardrail", "policy", "blocked by", "approval denied", "not permitted", "operation not allowed"):
		return ClassifiedError{ExitPolicyBlock, "Permission denied. Check file/directory permissions.\n  You may need to adjust permissions or run from a writable directory.", ""}
	case says("no space left", "disk full", "not enough space", "disk quota"):
		return ClassifiedError{ExitDiskFull, "Disk is full or quota exceeded. Free up space and try again.\n  Check Reflect's user state sessions directory for old sessions you can remove.", ""}
	case says("json", "unmarshal", "syntax error", "invalid character") && says("settings", "config", "parse"):
		return ClassifiedError{ExitConfig, "Invalid JSON in configuration. Check your Reflect settings.json files for syntax errors.\n  Tip: use a JSON linter to find the issue.", ""}
	case says("certificate", "tls", "x509"):
		return ClassifiedError{ExitNetwork, "TLS/certificate error. This may be caused by a corporate proxy, expired certificate, or network issue.\n  If behind a proxy, you may need to configure custom CA certificates.", ""}
	}
	return ClassifiedError{ExitGeneral, Reason(msg), ""}
}

func inBrackets(status int) string {
	if status == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d)", status)
}

// ClassifyErrorMessage returns the user-friendly message for an error.
func ClassifyErrorMessage(err error) string {
	return ClassifyError(err).Message
}
