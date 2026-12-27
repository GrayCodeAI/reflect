package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/features/evalloop"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/smartrouting"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/spf13/cobra"
)

func comparisonInputs(t *testing.T) []string {
	t.Helper()
	var paths []string
	for i, name := range []string{"economy", "fast"} {
		trial := evalloop.Trial{Task: "normalize-label", TaskHash: strings.Repeat("a", 64), Provider: "local_box", Model: name, Status: "passed", Duration: []string{"10s", "1s"}[i], CostUSD: float64(i + 1), PriceKnown: true, Output: "private transcript"}
		summary := evalLoopSummary{Requested: 1, Passed: 1, Trials: []evalloop.Trial{trial}}
		path := filepath.Join(t.TempDir(), "summary.json")
		if err := evalloop.SaveJSON(path, summary); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

func TestModelsCompareCommand(t *testing.T) {
	paths := comparisonInputs(t)
	for _, mode := range []string{"text", "json"} {
		cmd := newModelsCompareCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		args := paths
		if mode == "json" {
			args = append(args, "--json", "--prefer-latency")
		}
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "private transcript") {
			t.Fatal("leaked trial output")
		}
		if mode == "json" {
			var report smartrouting.Comparison
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Ranked) != 2 || report.Ranked[0].Model != "fast" {
				t.Fatalf("comparison=%s, err=%v", out.Bytes(), err)
			}
		} else if !strings.Contains(out.String(), "Selected local_box/economy passed 1/1") || !strings.Contains(out.String(), "2. fast") {
			t.Fatal(out.String())
		}
	}
}

type comparedClient struct {
	sidechatMockClient
	calls []types.ChatOptions
}

func (c *comparedClient) StreamChatContinue(_ context.Context, _ []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	c.calls = append(c.calls, opts)
	ch := make(chan types.RelayStreamEvent, 2)
	ch <- types.RelayStreamEvent{Type: "content", Content: "ready"}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn"}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestExecModelComparisonPinsRequest(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("RELAY_MODEL_CATALOG_PATH", filepath.Join(t.TempDir(), "models.json"))
	old := gateway.DefaultStore()
	gateway.SetDefaultStore(&gateway.MapStore{})
	t.Cleanup(func() { gateway.SetDefaultStore(old) })
	settings := reflectconfig.Settings{CustomProviders: []reflectconfig.CustomProviderConfig{{Name: "local-box", BaseURL: "https://example.invalid/v1", Model: "original"}}}
	paths := comparisonInputs(t)
	cmd := &cobra.Command{}
	cmd.Flags().StringArray("auto-model", nil, "")
	cmd.Flags().Bool("prefer-latency", false, "")
	if err := cmd.ParseFlags([]string{"--auto-model", paths[0], "--auto-model", paths[1]}); err != nil {
		t.Fatal(err)
	}
	if _, err := execComparison(cmd, "model.relay", "explicit"); err == nil {
		t.Fatal("overrode explicit recipe model")
	}
	if _, err := execComparison(cmd, "model.offline", ""); err == nil {
		t.Fatal("selected a provider for an offline harness")
	}
	report, err := execComparison(cmd, "model.relay", "")
	if err != nil {
		t.Fatal(err)
	}
	client := &comparedClient{}
	sess := engine.NewEvaluationSession(client, "local_box", "original", "test", tool.NewRegistry(), t.TempDir(), t.TempDir(), 1024)
	sess.LifecycleSvc().SetSmartRouting(&smartrouting.Config{Enabled: true, StrongModel: "another", SimpleModel: "another"})
	wrong := *report
	wrong.Provider = "other"
	if err := applyModelComparison(t.Context(), settings, sess, wrong); err == nil || sess.Model() != "original" {
		t.Fatal("accepted a different provider or changed the session")
	}
	if err := applyModelComparison(t.Context(), settings, sess, *report); err != nil {
		t.Fatal(err)
	}
	sess.AddUser("Say hello")
	events, err := sess.Stream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for event := range events {
		if event.Type == "error" {
			t.Fatal(event.Content)
		}
	}
	if len(client.calls) != 1 || client.calls[0].Provider != "local_box" || client.calls[0].Model != "economy" || settings.CustomProviders[0].Model != "original" {
		t.Fatalf("unexpected request or settings mutation: %+v", client.calls)
	}
}
