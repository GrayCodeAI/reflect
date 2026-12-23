package engine

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"

	engagent "github.com/GrayCodeAI/reflect/internal/engine/agent"
	"github.com/GrayCodeAI/reflect/internal/engine/branching"
	"github.com/GrayCodeAI/reflect/internal/provider/routing"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// bindingClient notes which provider and model each request names.
type bindingClient struct {
	mu   sync.Mutex
	seen []string
}

func (c *bindingClient) note(opts types.ChatOptions) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, opts.Provider+"/"+opts.Model)
}

func (c *bindingClient) Chat(_ context.Context, _ []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	c.note(opts)
	return mockTextResponse("Fine."), nil
}

func (c *bindingClient) StreamChatContinue(_ context.Context, _ []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	c.note(opts)
	ch := make(chan types.RelayStreamEvent, 2)
	ch <- types.RelayStreamEvent{Type: "content", Content: "Fine."}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn"}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

// After a change of model nothing may reach the earlier one: the user may have
// left a cloud provider for a server of their own.
func TestAChangedModelGetsEveryRequest(t *testing.T) {
	client := &bindingClient{}
	s := NewSessionWithClient(client, "openai", "gpt-4o", "", tool.NewRegistry(), false)
	s.LifecycleSvc().SetCascade(branching.NewCascadeRouter(s.Model(), routing.ModelRoles{}))
	for _, now := range [][2]string{{"anthropic", "claude-sonnet-4-6"}, {"my_box", "own-model"}} {
		s.SetProvider(now[0])
		s.SetModel(now[1])
		client.seen = nil
		prompts := []string{"ok", "who are you?", "fix the crash in the parser", "implement a new command line parser", "review the whole code for issues", "explain what a goroutine is"}
		for _, prompt := range prompts {
			s.AddUser(prompt)
			events, err := s.Stream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for range events {
			}
		}
		if n := len(client.seen); n < len(prompts) {
			t.Errorf("only %d requests for %d prompts", n, len(prompts))
		}
		// Requests that leave the model open.
		if _, err := s.GenerateTitle(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Chat(t.Context(), nil, types.ChatOptions{}); err != nil {
			t.Fatal(err)
		}
		want := now[0] + "/" + now[1]
		if i := slices.IndexFunc(client.seen, func(got string) bool { return got != want }); i >= 0 {
			t.Errorf("with %s chosen, request %d went to %s", want, i, client.seen[i])
		}
		small := map[string]string{"anthropic": "claude-haiku-4-5-20251001"}
		for mode, model := range map[engagent.SubAgentMode]string{engagent.SubAgentGeneral: now[1], engagent.SubAgentPlan: now[1], engagent.SubAgentExplore: cmp.Or(small[now[0]], now[1])} {
			if got := s.resolveSubAgentModel(mode); got != model {
				t.Errorf("with %s chosen, a sub-agent for %q uses %s, want %s", want, mode, got, model)
			}
		}
		if got := s.compactModel(); got != cmp.Or(small[now[0]], now[1]) {
			t.Errorf("with %s chosen, %s writes the summaries", want, got)
		}
	}
}
