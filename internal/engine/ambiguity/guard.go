// Package ambiguity implements a fast deterministic pre-flight ambiguity guard
// and CAPA preference matching to avoid guessing across high-impact forks
// before code mutations start (inspired by Ask or Assume?, ClarifyCodeBench,
// and CAPA).
package ambiguity

import (
	"fmt"
	"regexp"
	"strings"
)

// AmbiguityThreshold is the score above which an underspecified interactive
// mutation request triggers a pre-flight clarification pause.
const AmbiguityThreshold = 0.55

// ResolvedPreference represents a previously answered clarification from
// CAPA memory (taste clarifications store) or durable spec interview notes.
type ResolvedPreference struct {
	Question string
	Answer   string
	Decision string
	Topic    string
	Keywords []string
}

// Input holds the turn state needed to score ambiguity deterministically.
type Input struct {
	Prompt      string
	WorkingDir  string
	SpecSlug    string
	InterviewMD string
	Resolved    []ResolvedPreference
	Interactive bool
	IsSubAgent  bool
	IsEval      bool
}

// Result reports whether a prompt should pause to clarify before mutating,
// along with any matched CAPA preferences that should be injected into context.
type Result struct {
	Score            float64
	ShouldPause      bool
	Reasons          []string
	UnresolvedTopics []string
	MatchedResolved  []ResolvedPreference
	SystemHint       string
}

type forkCategory struct {
	name            string
	triggers        []string
	concreteChoices []string
}

var forkCategories = []forkCategory{
	{
		name:            "authentication",
		triggers:        []string{"auth", "authentication", "login", "signup", "accounts", "rbac", "permissions"},
		concreteChoices: []string{"jwt", "oauth", "oauth2", "oidc", "session cookie", "passkey", "magic link", "clerk", "auth0", "api key"},
	},
	{
		name:            "storage",
		triggers:        []string{"database", "db", "persistence", "persist", "storage", "cache", "backend state"},
		concreteChoices: []string{"sqlite", "postgres", "postgresql", "mysql", "redis", "badger", "bolt", "json file", "in-memory", "dynamodb"},
	},
	{
		name:            "api_transport",
		triggers:        []string{"api", "endpoints", "backend", "webhook", "realtime", "sync"},
		concreteChoices: []string{"rest", "graphql", "grpc", "websocket", "sse", "trpc", "json-rpc"},
	},
	{
		name:            "ui_framework",
		triggers:        []string{"dashboard", "ui", "frontend", "interface", "portal", "page", "theme"},
		concreteChoices: []string{"tailwind", "shadcn", "react", "vue", "svelte", "htmx", "vanilla html", "bubbletea", "lipgloss"},
	},
	{
		name:            "billing_notifications",
		triggers:        []string{"billing", "payments", "subscription", "checkout", "notifications", "emails"},
		concreteChoices: []string{"stripe", "paddle", "lemonsqueezy", "sendgrid", "resend", "postmark", "ses", "smtp"},
	},
	{
		name:            "runtime_queue",
		triggers:        []string{"queue", "worker", "jobs", "deploy", "deployment", "hosting"},
		concreteChoices: []string{"asynq", "temporal", "kafka", "nats", "rabbitmq", "sqs", "docker", "fly.io", "kubernetes", "systemd"},
	},
}

var (
	reFileOrCodeRef = regexp.MustCompile("([A-Za-z0-9_-]+/[A-Za-z0-9_./-]+|\\b[A-Za-z0-9_-]+\\.(go|ts|tsx|js|jsx|py|rs|java|rb|sql|yaml|yml|json|md)\\b|`[^`]+`)")
	reMutateVerb    = regexp.MustCompile(`\b(build|implement|create|add|refactor|migrate|replace|redesign|split|integrate|setup|set up|design|make|convert|update|fix|rewrite|architect)\b`)
	reReadOnlyLead  = regexp.MustCompile(`^(explain|what is|what does|how does|why does|show me|list|status|summarize|summarise|read|search|find|check|inspect|review|diff|hi|hello|thanks|thank you)\b`)
	hedgingMarkers  = []string{" or ", "maybe", "something like", "whatever works", "not sure", "clean up", "make it better", "improve", "etc."}
)

// Evaluate scores prompt ambiguity deterministically and suppresses forks
// already settled by CAPA preferences or spec interview notes.
func Evaluate(in Input) Result {
	prompt := strings.TrimSpace(in.Prompt)
	var out Result
	if prompt == "" {
		return out
	}

	out.MatchedResolved = matchResolved(in.Resolved, prompt)

	// Do not trigger pre-flight clarification on slash commands, subagents,
	// headless/eval turns, non-interactive sessions, or pure read/Q&A requests.
	lower := strings.ToLower(prompt)
	if !in.Interactive || in.IsSubAgent || in.IsEval || strings.HasPrefix(prompt, "/") {
		return out
	}
	if reReadOnlyLead.MatchString(lower) && !reMutateVerb.MatchString(lower) {
		return out
	}
	if !reMutateVerb.MatchString(lower) {
		return out
	}

	tokens := tokenizeLower(lower)
	words := strings.Fields(lower)
	hasConcreteTarget := reFileOrCodeRef.MatchString(prompt)
	score := 0.0

	if len(words) <= 12 && !hasConcreteTarget {
		score += 0.35
		out.Reasons = append(out.Reasons, "broad mutation request with minimal file/symbol scope")
	}

	hasHedge := false
	for _, marker := range hedgingMarkers {
		if strings.Contains(lower, marker) {
			hasHedge = true
			break
		}
	}
	if hasHedge {
		score += 0.25
		out.Reasons = append(out.Reasons, "open alternatives or unquantified criteria")
	}

	interviewLower := strings.ToLower(in.InterviewMD)
	for _, cat := range forkCategories {
		if !containsAnyWord(lower, tokens, cat.triggers) {
			continue
		}
		if containsAnyWord(lower, tokens, cat.concreteChoices) {
			continue
		}
		if settledByContext(cat, interviewLower, out.MatchedResolved) {
			continue
		}
		score += 0.30
		out.UnresolvedTopics = append(out.UnresolvedTopics, cat.name)
		out.Reasons = append(out.Reasons, fmt.Sprintf("unspecified %s choice", strings.ReplaceAll(cat.name, "_", "/")))
	}

	if len(out.MatchedResolved) > 0 && len(out.UnresolvedTopics) == 0 && !hasHedge {
		score -= 0.20 * float64(len(out.MatchedResolved))
	}

	if score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	out.Score = score

	if score >= AmbiguityThreshold && len(out.Reasons) > 0 {
		out.ShouldPause = true
		out.SystemHint = formatGuardHint(out.Score, out.Reasons, out.UnresolvedTopics)
	}
	return out
}

// FormatResolvedPreferencesBlock formats CAPA resolved preferences into a
// compact system context fragment.
func FormatResolvedPreferencesBlock(prefs []ResolvedPreference, limit int) string {
	if len(prefs) == 0 {
		return ""
	}
	if limit <= 0 || limit > len(prefs) {
		limit = len(prefs)
	}
	var b strings.Builder
	b.WriteString("<capa_clarification_memory>\n")
	b.WriteString("Apply these previously confirmed preferences without re-asking unless the user asks to change them:\n")
	for _, p := range prefs[:limit] {
		val := strings.TrimSpace(p.Answer)
		if dec := strings.TrimSpace(p.Decision); dec != "" && !strings.EqualFold(dec, val) && !strings.EqualFold(dec, p.Topic) {
			val = fmt.Sprintf("%s (%s)", val, dec)
		}
		fmt.Fprintf(&b, "- %s -> %s\n", strings.TrimSpace(p.Question), val)
	}
	b.WriteString("</capa_clarification_memory>")
	return b.String()
}

// BlastRadiusFollowup returns an optional reminder appended to high-blast-radius
// notifications when open architectural choices remain unresolved.
func BlastRadiusFollowup(callCount int, unresolved []string) string {
	if callCount <= 0 || len(unresolved) == 0 {
		return ""
	}
	return fmt.Sprintf("Ambiguity guard note: %d planned mutations touch open choice(s) (%s); confirm intent if any assumption feels risky.", callCount, strings.Join(unresolved, ", "))
}

func formatGuardHint(score float64, reasons, topics []string) string {
	focus := strings.Join(reasons, "; ")
	if len(topics) > 0 {
		focus = fmt.Sprintf("%s (open choices: %s)", focus, strings.Join(topics, ", "))
	}
	return fmt.Sprintf(
		"<preflight_ambiguity_guard score=\"%.2f\">\n"+
			"Before editing files or running destructive commands, note that this request is underspecified: %s.\n"+
			"Ask 1-3 concise, high-leverage clarifying questions using AskUserQuestion covering ONLY the unresolved choices above, then proceed once answered. Do not ask redundant questions already answered in <capa_clarification_memory> or interview notes.\n"+
			"</preflight_ambiguity_guard>",
		score, focus,
	)
}

func matchResolved(resolved []ResolvedPreference, prompt string) []ResolvedPreference {
	if len(resolved) == 0 {
		return nil
	}
	ptoks := tokenizeLower(strings.ToLower(prompt))
	var out []ResolvedPreference
	for _, pref := range resolved {
		hit := false
		for _, kw := range pref.Keywords {
			if _, ok := ptoks[strings.ToLower(kw)]; ok {
				hit = true
				break
			}
		}
		if !hit && pref.Topic != "" {
			for tok := range tokenizeLower(strings.ToLower(pref.Topic)) {
				if _, ok := ptoks[tok]; ok {
					hit = true
					break
				}
			}
		}
		if !hit {
			for tok := range tokenizeLower(strings.ToLower(pref.Question)) {
				if len(tok) >= 5 {
					if _, ok := ptoks[tok]; ok {
						hit = true
						break
					}
				}
			}
		}
		if hit {
			out = append(out, pref)
		}
	}
	return out
}

func settledByContext(cat forkCategory, interviewLower string, matched []ResolvedPreference) bool {
	if interviewLower != "" {
		hasTrigger := containsAnyWord(interviewLower, tokenizeLower(interviewLower), cat.triggers)
		hasChoice := containsAnyWord(interviewLower, tokenizeLower(interviewLower), cat.concreteChoices)
		if hasTrigger || hasChoice {
			return true
		}
	}
	catName := strings.ReplaceAll(cat.name, "_", " ")
	for _, pref := range matched {
		combined := strings.ToLower(pref.Question + " " + pref.Topic + " " + pref.Decision + " " + pref.Answer)
		if strings.Contains(combined, catName) || containsAnyWord(combined, tokenizeLower(combined), cat.triggers) || containsAnyWord(combined, tokenizeLower(combined), cat.concreteChoices) {
			return true
		}
	}
	return false
}

func containsAnyWord(lower string, tokens map[string]struct{}, terms []string) bool {
	for _, t := range terms {
		if strings.Contains(t, " ") {
			if strings.Contains(lower, t) {
				return true
			}
			continue
		}
		if _, ok := tokens[t]; ok {
			return true
		}
	}
	return false
}

func tokenizeLower(lower string) map[string]struct{} {
	parts := strings.FieldsFunc(lower, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	set := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		if p != "" {
			set[p] = struct{}{}
		}
	}
	return set
}
