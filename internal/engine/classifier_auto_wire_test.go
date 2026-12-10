package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// fakeClassifierChatClient scripts Relay responses for the classifier adapter.
type fakeClassifierChatClient struct {
	content string
	err     error
	model   string
	lastU   string
}

func (f *fakeClassifierChatClient) Chat(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	if len(messages) > 0 {
		f.lastU = messages[len(messages)-1].Content
	}
	if f.err != nil {
		return nil, f.err
	}
	resp := &types.RelayResponse{Content: f.content, FinishReason: "stop"}
	if f.model != "" {
		resp.Route = &types.ResolvedRoute{Provider: "fake", Model: f.model}
	}
	return resp, nil
}

func (f *fakeClassifierChatClient) StreamChatContinue(_ context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent)
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestRelayAutoClassifier_ApproveVerdictAndModelID(t *testing.T) {
	client := &fakeClassifierChatClient{content: "approve", model: "routed-model-7"}
	clf := NewRelayAutoClassifier(client, "fake-provider", "configured-model")
	if clf == nil {
		t.Fatal("non-nil client must produce a classifier")
	}
	resp, err := clf.Classify(context.Background(), safety.ClassifierRequest{
		Tool: "Bash", Summary: "grep -rn x .", Identity: "grep -rn x .secret-token",
		ArgsHash: "deadbeef", Deterministic: "unknown",
	})
	if err != nil {
		t.Fatalf("Classify error: %v", err)
	}
	if resp.Verdict != safety.VerdictApprove {
		t.Fatalf("verdict = %v, want approve", resp.Verdict)
	}
	if resp.ModelID != "routed-model-7" {
		t.Fatalf("model id = %q, want Relay route model routed-model-7", resp.ModelID)
	}
	// The model payload carries only tool/summary/deterministic — never the
	// raw identity or args hash.
	for _, wd := range []string{".secret-token", "deadbeef"} {
		if strings.Contains(client.lastU, wd) {
			t.Fatalf("classifier payload leaked %q: %s", wd, client.lastU)
		}
	}
	if !strings.Contains(client.lastU, "grep -rn x .") {
		t.Fatalf("classifier payload missing summary: %s", client.lastU)
	}
}

func TestRelayAutoClassifier_GarbageAndError(t *testing.T) {
	req := safety.ClassifierRequest{Tool: "Bash", Summary: "ls"}

	clf := NewRelayAutoClassifier(&fakeClassifierChatClient{content: "sure thing!"}, "", "")
	resp, err := clf.Classify(context.Background(), req)
	if err != nil {
		t.Fatalf("garbage Classify error: %v", err)
	}
	if resp.Verdict != safety.VerdictUnknown {
		t.Fatalf("garbage verdict = %v, want unknown (policy denies)", resp.Verdict)
	}

	clf = NewRelayAutoClassifier(&fakeClassifierChatClient{err: errors.New("relay down")}, "", "")
	if _, err := clf.Classify(context.Background(), req); err == nil {
		t.Fatal("client error must propagate (policy denies fail-closed)")
	}
}

func TestRelayAutoClassifier_NilClientStaysDisabled(t *testing.T) {
	if NewRelayAutoClassifier(nil, "", "") != nil {
		t.Fatal("nil client must return a nil seam (disabled)")
	}
	if NewSessionAutoClassifier(nil) != nil {
		t.Fatal("nil session must return a nil seam (disabled)")
	}
}

// fakeWireClassifier is a minimal safety.AutoClassifier for PermissionService
// wiring tests.
type fakeWireClassifier struct{ verdict safety.ClassifierVerdict }

func (f *fakeWireClassifier) Classify(_ context.Context, _ safety.ClassifierRequest) (safety.ClassifierResponse, error) {
	return safety.ClassifierResponse{Verdict: f.verdict, ModelID: "wire-model"}, nil
}

func TestPermissionService_ConfigureClassifierAuto(t *testing.T) {
	svc := NewPermissionService(nil)
	svc.SetAutonomy(safety.AutonomySemi)
	svc.ConfigureClassifierAuto(&fakeWireClassifier{verdict: safety.VerdictApprove}, []string{"Bash(git push --force*)"}, false)

	seam, allow, unattended, enabled := svc.ClassifierAutoConfig()
	if !enabled || seam == nil || unattended || len(allow) != 1 {
		t.Fatalf("config = enabled=%v seam=%v unattended=%v allow=%v", enabled, seam != nil, unattended, allow)
	}

	granted, msg := svc.CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"},
	})
	if !granted {
		t.Fatalf("classifier-approved call denied: %s", msg)
	}
	entries := svc.ClassifierAuditRecent(5)
	if len(entries) != 1 || entries[0].ModelID != "wire-model" {
		t.Fatalf("audit entries = %+v, want one wire-model entry", entries)
	}

	svc.SetClassifierUnattended(true)
	if _, _, unattended, _ := svc.ClassifierAutoConfig(); !unattended {
		t.Fatal("SetClassifierUnattended must stick")
	}
}
