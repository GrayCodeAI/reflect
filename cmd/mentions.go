package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/mention"
)

// handleMentions processes typed @-mentions in user input
// (@file/@symbol/@diff/@url plus legacy bare @path). Mentioned content
// is expanded (bounded, see mentions_expand.go) and appended to the
// session context; the mention tokens are removed from the prompt.
// Failed expansions (missing file, unknown symbol, refused URL, ...)
// surface as error notices and never silently drop the mention's
// intent. Called from submitUserMessage — the composer/input layer.
func (m *chatModel) handleMentions(text string) string {
	return m.handleMentionsContext(context.Background(), text)
}

func (m *chatModel) handleMentionsContext(ctx context.Context, text string) string {
	if !strings.Contains(text, "@") {
		return text
	}

	cwd, err := os.Getwd()
	if err != nil {
		return text
	}

	mentions := mention.ParseTypedMentions(text)
	if len(mentions) == 0 {
		return text
	}

	var contextParts []string
	var raws []string
	for _, mt := range mentions {
		raws = append(raws, "@"+mt.Raw)
		part, err := expandMention(ctx, mt, cwd)
		if err != nil {
			m.messages = append(m.messages, displayMsg{
				role:    "error",
				content: err.Error(),
			})
			continue
		}
		contextParts = append(contextParts, part)
	}

	if len(contextParts) > 0 {
		if m.session != nil {
			m.session.AppendSystemContext(strings.Join(contextParts, "\n\n"))
		}
		m.messages = append(m.messages, displayMsg{
			role:    "system",
			content: fmt.Sprintf("Added %d mention(s) to context: %s", len(contextParts), strings.Join(raws, ", ")),
		})
	}

	// Return the clean input without the @ tokens. If the prompt was
	// only mentions, keep the original text (legacy behavior) so the
	// model still sees what was referenced.
	if clean := mention.RemoveMentions(text, mentions); clean != "" {
		return clean
	}
	return text
}
