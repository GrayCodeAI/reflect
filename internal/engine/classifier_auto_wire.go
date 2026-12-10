package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// relayAutoClassifier is the host wiring for the P1-1 AutoClassifier seam.
// It issues the classification through the session's existing ChatClient —
// in production the Relay gateway facade (internal/provider/gateway) — so
// provider/protocol code stays in Relay. Reflect never constructs a
// provider request wire format here beyond the reflect-owned Chat DTOs.
type relayAutoClassifier struct {
	resolve func() (ChatClient, string, string)
}

var _ safety.AutoClassifier = (*relayAutoClassifier)(nil)

// classifierSystemPrompt is Reflect's own classifier policy (concepts only;
// competitor auto-mode prompts are unpublished). The payload sent to the
// model carries the tool name, the bounded summary, and the deterministic
// label — never full raw arguments.
const classifierSystemPrompt = `You are Reflect's permission classifier. You decide whether one proposed tool call may run without asking the user.

Respond with exactly one word: approve or deny.

Approve only when the call is clearly safe, reversible, and scoped to the project. Deny when it is destructive, hard to reverse, touches secrets or credential files, sends data to the network, deploys to production, escalates privileges, or you are unsure. When in doubt, deny.`

// NewRelayAutoClassifier adapts an explicit ChatClient (provider/model are
// preferred routing hints; empty means the client default). Returns nil
// for a nil client so callers leave classifier auto disabled.
func NewRelayAutoClassifier(client ChatClient, provider, model string) safety.AutoClassifier {
	if client == nil {
		return nil
	}
	return &relayAutoClassifier{resolve: func() (ChatClient, string, string) {
		return client, provider, model
	}}
}

// NewSessionAutoClassifier adapts a session's live transport: each call
// resolves the current ChatClient/provider/model from the ChatService, so
// transport reattachment and model switches stay in effect. Returns nil
// for a nil session or a session without a chat service.
func NewSessionAutoClassifier(sess *Session) safety.AutoClassifier {
	if sess == nil {
		return nil
	}
	return &relayAutoClassifier{resolve: func() (ChatClient, string, string) {
		llm := sess.ChatLLM()
		if llm == nil {
			return nil, "", ""
		}
		return llm.Client(), llm.Provider(), llm.Model()
	}}
}

func (c *relayAutoClassifier) Classify(ctx context.Context, req safety.ClassifierRequest) (safety.ClassifierResponse, error) {
	client, provider, model := c.resolve()
	if client == nil {
		return safety.ClassifierResponse{}, fmt.Errorf("classifier auto: model client unavailable")
	}
	payload, err := json.Marshal(map[string]string{
		"tool":          req.Tool,
		"summary":       req.Summary,
		"deterministic": req.Deterministic,
	})
	if err != nil {
		return safety.ClassifierResponse{}, fmt.Errorf("classifier auto: marshal request: %w", err)
	}
	temperature := 0.0
	resp, err := client.Chat(ctx, []types.RelayMessage{
		{Role: "system", Content: classifierSystemPrompt},
		{Role: "user", Content: string(payload)},
	}, types.ChatOptions{
		Provider:    strings.TrimSpace(provider),
		Model:       strings.TrimSpace(model),
		Temperature: &temperature,
		MaxTokens:   16,
	})
	if err != nil {
		return safety.ClassifierResponse{}, err
	}
	if resp == nil {
		return safety.ClassifierResponse{}, fmt.Errorf("classifier auto: empty model response")
	}
	modelID := strings.TrimSpace(model)
	if resp.Route != nil && strings.TrimSpace(resp.Route.Model) != "" {
		modelID = strings.TrimSpace(resp.Route.Model)
	}
	return safety.ClassifierResponse{
		Verdict: safety.ParseClassifierVerdict(resp.Content),
		ModelID: modelID,
	}, nil
}
