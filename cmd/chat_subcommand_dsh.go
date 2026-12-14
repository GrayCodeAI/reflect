package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/types"
)

type goalSubcommand struct{}

func (g *goalSubcommand) Name() string      { return "goal" }
func (g *goalSubcommand) Aliases() []string { return nil }
func (g *goalSubcommand) Description() string {
	return "inspect or manage session goal and auto rounds"
}

func (g *goalSubcommand) Usage() string {
	return "/goal [<objective>|edit <objective>|pause|resume|clear]"
}

func (g *goalSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active session."})
		return m, nil
	}
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/goal"))
	gt := m.session.Goals()
	drv := m.session.GoalDriver()

	switch {
	case raw == "":
		if gt == nil || gt.ActiveGoal == nil {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No active session goal.\nUsage: " + g.Usage()})
			return m, nil
		}
		st := drv.State()
		m.messages = append(m.messages, displayMsg{
			role:    "system",
			content: fmt.Sprintf("Goal (%s): %s (round %d/%d, armed=%t)", gt.ActiveGoal.Status, gt.ActiveGoal.Description, st.Round, st.MaxRounds, st.Armed),
		})
		return m, nil

	case strings.EqualFold(raw, "clear"):
		if drv != nil {
			drv.Disarm()
		}
		if gt != nil && gt.ActiveGoal != nil {
			_ = gt.CompleteGoal(gt.ActiveGoal.ID)
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: "Goal cleared."})
		return m, nil

	case strings.EqualFold(raw, "pause"):
		if drv != nil {
			drv.Disarm()
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: "Automatic goal rounds paused."})
		return m, nil

	case strings.EqualFold(raw, "resume"):
		if gt == nil || gt.ActiveGoal == nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: "No active goal to resume. Usage: /goal <objective>"})
			return m, nil
		}
		if drv != nil {
			drv.Arm(gt.ActiveGoal.ID, gt.ActiveGoal.Description, 8)
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Resumed goal: %s", gt.ActiveGoal.Description)})
		return m, nil

	case strings.HasPrefix(strings.ToLower(raw), "edit "):
		obj := strings.TrimSpace(raw[5:])
		if obj == "" {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /goal edit <objective>"})
			return m, nil
		}
		if gt != nil {
			newG := gt.AddGoal(obj)
			_ = gt.StartGoal(newG.ID)
			if drv != nil {
				drv.Arm(newG.ID, obj, 8)
			}
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: "Updated goal objective: " + obj})
		return m, nil

	default:
		if gt != nil {
			goalObj := gt.AddGoal(raw)
			_ = gt.StartGoal(goalObj.ID)
			if drv != nil {
				drv.Arm(goalObj.ID, raw, 8)
			}
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: "Goal armed: " + raw})
		return m, nil
	}
}

type sidechatSubcommand struct{}

func (s *sidechatSubcommand) Name() string      { return "sidechat" }
func (s *sidechatSubcommand) Aliases() []string { return nil }
func (s *sidechatSubcommand) Description() string {
	return "ask an ephemeral side question without polluting session history"
}
func (s *sidechatSubcommand) Usage() string { return "/sidechat <question>" }

func (s *sidechatSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	question := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/sidechat"))
	if question == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /sidechat <question>"})
		return m, nil
	}
	if m.session == nil || m.session.ChatLLM() == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Sidechat unavailable: no LLM client configured."})
		return m, nil
	}

	// Copy conversation snapshot + ask ephemerally without mutating Persistence().
	snapshot := m.session.Persistence().RawMessages()
	sideMsgs := append(snapshot, types.RelayMessage{
		Role:    "user",
		Content: "[Sidechat question — answer concisely using context above without changing active tasks]\n" + question,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := m.session.ChatLLM().Chat(ctx, sideMsgs, types.ChatOptions{
		Provider: m.session.ChatLLM().Provider(),
		Model:    m.session.ChatLLM().Model(),
	})
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Sidechat error: " + err.Error()})
		return m, nil
	}
	ans := ""
	if resp != nil {
		ans = strings.TrimSpace(resp.Content)
	}
	if ans == "" {
		ans = "(empty response)"
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: "[Sidechat]\n" + ans})
	return m, nil
}

func init() {
	subcommandRegistry.Register(&goalSubcommand{})
	subcommandRegistry.Register(&sidechatSubcommand{})
}
