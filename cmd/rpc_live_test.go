package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/rpc"
)

// TestLiveRPCPrompt is the end-to-end live-provider smoke test for the
// RPC prompt path. It is skipped unless REFLECT_RPC_LIVE=1 and at least
// one provider API key is present. It pipes a real prompt record through
// the real session factory (same as `reflect rpc`) and asserts the
// protocol contract: an immediate started response, then a settled event.
func TestLiveRPCPrompt(t *testing.T) {
	if os.Getenv("REFLECT_RPC_LIVE") != "1" {
		t.Skip("set REFLECT_RPC_LIVE=1 with a provider API key to run the live RPC prompt smoke test")
	}
	keyPresent := false
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY"} {
		if os.Getenv(k) != "" {
			keyPresent = true
		}
	}
	if !keyPresent {
		t.Skip("no provider API key in environment")
	}

	settings := reflectconfig.LoadSettings()
	newSession := newConfiguredReflectSessionFactory(settings, logger.New(os.Stderr, logger.Error))
	factory := func(cwd string) (*engine.Session, error) {
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		systemPrompt, err := buildSystemPromptWithOptions(cwd, true, true)
		if err != nil {
			return nil, err
		}
		return newSession(cwd, systemPrompt, "")
	}

	srv := rpc.New(factory)
	input := `{"id":"live-1","type":"prompt","message":"Reply with exactly: RPC_OK","cwd":` + jsonEncode(t, t.TempDir()) + `}` + "\n"
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background(), strings.NewReader(input), &out)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(120 * time.Second):
		t.Fatal("live RPC prompt timed out")
	}
	var sawStarted, sawSettled bool
	sc := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	sc.Buffer(make([]byte, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		var rec struct {
			Type    string          `json:"type"`
			Command string          `json:"command"`
			Success *bool           `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(sc.Text()), &rec); err != nil {
			t.Fatalf("bad record %q: %v", sc.Text(), err)
		}
		if rec.Type == "response" && rec.Command == "prompt" && rec.Success != nil && *rec.Success {
			sawStarted = true
		}
		if rec.Type == "agent_settled" {
			sawSettled = true
		}
	}
	if !sawStarted {
		t.Fatalf("no started response for live prompt; output:\n%s", out.String())
	}
	if !sawSettled {
		t.Fatalf("no agent_settled event for live prompt; output:\n%s", out.String())
	}
}

func jsonEncode(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
