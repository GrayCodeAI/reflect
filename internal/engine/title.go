package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// GenerateTitle derives a concise, descriptive title for the session.
// It attempts LLM-based summarization (3–6 words) on the initial conversation turns,
// falling back to the deterministic JournalTitle if LLM titling is unavailable or fails.
func (s *Session) GenerateTitle(ctx context.Context) (string, error) {
	if s == nil {
		return "Untitled Session", nil
	}

	s.mu.RLock()
	provider := s.harness.title
	s.mu.RUnlock()
	if provider == nil {
		provider = generateTitleWithFallback
	}
	titleCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	title, err := provider(titleCtx, s)
	if err != nil {
		return "", err
	}
	title = sanitizeTitle(title)
	if title == "" {
		return "", fmt.Errorf("title provider returned an empty title")
	}
	if j := s.Persistence().Journal(); j != nil {
		j.AppendSessionTitle(title)
	}
	return title, nil
}

func generateTitleWithFallback(ctx context.Context, s *Session) (string, error) {
	if j := s.Persistence().Journal(); j != nil && s.ChatLLM() != nil {
		j.AppendSessionTitleLLMRequest(s.ChatLLM().Model())
	}
	title, err := s.generateTitleLLM(ctx)
	if err != nil || title == "" {
		return s.JournalTitle(), nil
	}
	return title, nil
}

func (s *Session) generateTitleLLM(ctx context.Context) (string, error) {
	msgs := s.Persistence().Messages()
	if len(msgs) == 0 {
		return "", fmt.Errorf("no messages to generate title from")
	}

	// Collect first user message and optional assistant reply
	var userMsg, assistantMsg string
	for _, m := range msgs {
		if m.Role == "user" && userMsg == "" {
			userMsg = m.Content
		} else if m.Role == "assistant" && userMsg != "" && assistantMsg == "" {
			assistantMsg = m.Content
			break
		}
	}

	if userMsg == "" {
		return "", fmt.Errorf("no user message found")
	}

	if len(userMsg) > 500 {
		userMsg = toolsafety.TruncateToUTF8Boundary(userMsg, 500)
	}
	if len(assistantMsg) > 500 {
		assistantMsg = toolsafety.TruncateToUTF8Boundary(assistantMsg, 500)
	}

	titlePrompt := fmt.Sprintf(
		"Generate a concise 3 to 6 word title summarizing the user's intent in this session. Return ONLY the title text, with no quotes, no markdown, and no trailing period.\n\nUser request: %s",
		userMsg,
	)
	if assistantMsg != "" {
		titlePrompt += fmt.Sprintf("\nAssistant response summary: %s", assistantMsg)
	}

	llm := s.ChatLLM()
	if llm == nil {
		return "", fmt.Errorf("no chat client available")
	}

	// Fast streaming call for title generation
	reqMsgs := []types.RelayMessage{
		{
			Role:    "user",
			Content: titlePrompt,
		},
	}

	start := time.Now()
	result, err := llm.Stream(ctx, reqMsgs, types.ChatOptions{})
	if err != nil {
		return "", err
	}
	defer result.Close()

	var sb strings.Builder
	var used *types.RelayUsage
	for ev := range result.Events {
		if ev.Type == "content" {
			sb.WriteString(ev.Content)
		}
		if ev.Usage != nil {
			used = ev.Usage
		}
	}
	s.recordUsage(nil, used, llm.Provider(), llm.Model(), "title", start, false)

	raw := strings.TrimSpace(sb.String())
	cleaned := sanitizeTitle(raw)
	if cleaned == "" {
		return "", fmt.Errorf("empty title returned by LLM")
	}

	return cleaned, nil
}

func sanitizeTitle(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`+"`")
	s = strings.TrimPrefix(s, "Title:")
	s = strings.TrimPrefix(s, "title:")
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ".")
	if chars := []rune(s); len(chars) > 80 {
		s = string(chars[:80])
	}
	return s
}

// TriggerAutoTitleAsync fires a non-blocking once-per-session LLM title
// generation pass on the first conversation turn, logging session.title on success.
func (s *Session) TriggerAutoTitleAsync(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.titleStarted {
		s.mu.Unlock()
		return
	}
	s.titleStarted = true
	s.mu.Unlock()

	if j := s.Persistence().Journal(); j != nil && len(j.OfType("session.title")) > 0 {
		return
	}
	bgCtx := context.WithoutCancel(ctx)
	go func() {
		_, _ = s.GenerateTitle(bgCtx)
	}()
}
