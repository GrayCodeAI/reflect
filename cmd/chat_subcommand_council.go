package cmd

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

// councilSubcommand implements the /council slash command. It
// runs a 3-stage multi-model discussion: query all council models,
// rank the responses, then have the chairman synthesize.
type councilSubcommand struct{}

func (co *councilSubcommand) Name() string      { return "council" }
func (co *councilSubcommand) Aliases() []string { return nil }
func (co *councilSubcommand) Description() string {
	return "convene a multi-model council to discuss a question"
}
func (co *councilSubcommand) Usage() string { return "/council <question>" }
func (co *councilSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if len(args) < 1 {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /council <question>"})
		return m, nil
	}
	query := strings.TrimSpace(strings.TrimPrefix(text, "/council"))
	cfg := engine.CouncilConfig{
		Models:   engine.DefaultCouncilModels(),
		Chairman: m.session.Model(),
	}
	sess := m.session
	label := fmt.Sprintf("%s Council · %s · chaired by %s", icons.Robot(), strings.Join(cfg.Models, ", "), cfg.Chairman)
	return m.startLocalOperation(label, func(ctx context.Context) ([]displayMsg, error) {
		result, err := engine.RunCouncil(ctx, query, cfg, sess)
		if err != nil {
			return nil, fmt.Errorf("council: %w", err)
		}
		var messages []displayMsg
		for _, r := range result.Responses {
			preview := truncateWithEllipsis(r.Response, 203)
			messages = append(messages, displayMsg{role: "system", content: fmt.Sprintf("  [%s] %s", r.Model, preview)})
		}

		messages = append(messages, displayMsg{role: "system", content: "Rankings"})
		for _, r := range result.Rankings {
			preview := truncateWithEllipsis(r.Ranking, 203)
			messages = append(messages, displayMsg{role: "system", content: fmt.Sprintf("  [%s] %s", r.Model, preview)})
		}

		messages = append(messages, displayMsg{role: "system", content: "Synthesis"})
		messages = append(messages, displayMsg{role: "assistant", content: result.Synthesis})
		return messages, nil
	})

}

func init() {
	subcommandRegistry.Register(&councilSubcommand{})
}
