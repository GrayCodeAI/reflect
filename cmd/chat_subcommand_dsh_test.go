package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type sidechatMockClient struct{}

func (sidechatMockClient) Chat(_ context.Context, _ []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	return &types.RelayResponse{Content: "Sideanswer: use SHA-256."}, nil
}

func (sidechatMockClient) StreamChatContinue(_ context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	return &types.StreamResult{}, nil
}

func TestDSHSubcommands_GoalFeedbackSidechat(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	sess := engine.NewSessionWithClient(sidechatMockClient{}, "test", "test-model", "sys", nil, false)
	sess.AddUser("main prompt")
	beforeLen := len(sess.Persistence().RawMessagesView())

	m := &chatModel{
		session:   sess,
		sessionID: sess.SessionID(),
	}

	// /goal arms objective + pause
	goalCmd, ok := subcommandRegistry.Lookup("goal")
	if !ok {
		t.Fatal("/goal not registered")
	}
	next, _ := goalCmd.Handle(m, []string{"Ship", "v2"}, "/goal Ship v2")
	cm := next.(*chatModel)
	if st := sess.GoalDriver().State(); !st.Armed || st.Objective != "Ship v2" {
		t.Fatalf("expected armed goal Ship v2, got %+v", st)
	}
	_, _ = goalCmd.Handle(cm, []string{"pause"}, "/goal pause")
	if sess.GoalDriver().State().Armed {
		t.Fatal("expected /goal pause to disarm driver")
	}

	// /feedback logs FeedbackRecord without adding a message
	fbCmd, ok := subcommandRegistry.Lookup("feedback")
	if !ok {
		t.Fatal("/feedback not registered")
	}
	next, _ = fbCmd.Handle(cm, []string{"Great"}, "/feedback Great tool use")
	cm = next.(*chatModel)
	events := sess.Persistence().Journal().OfType(eventlog.FeedbackRecord)
	if len(events) != 1 {
		t.Fatalf("expected 1 FeedbackRecord event, got %d", len(events))
	}

	// /sidechat answers question without mutating persisted session messages
	scCmd, ok := subcommandRegistry.Lookup("sidechat")
	if !ok {
		t.Fatal("/sidechat not registered")
	}
	next, _ = scCmd.Handle(cm, []string{"what"}, "/sidechat what hash?")
	cm = next.(*chatModel)
	if len(sess.Persistence().RawMessagesView()) != beforeLen {
		t.Fatalf("sidechat polluted main session history: %d != %d", len(sess.Persistence().RawMessagesView()), beforeLen)
	}
	lastMsg := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(lastMsg, "Sideanswer: use SHA-256.") {
		t.Fatalf("unexpected sidechat output: %q", lastMsg)
	}
}
