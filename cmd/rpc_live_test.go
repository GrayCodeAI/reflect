package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
// RPC prompt path. Explicit live checks must obtain the requested answer.
// A settled stream alone is not proof of success: errors also settle.
func TestLiveRPCPrompt(t *testing.T) {
	if os.Getenv("REFLECT_RPC_LIVE") != "1" {
		t.Skip("set REFLECT_RPC_LIVE=1 with a provider API key to run the live RPC prompt smoke test")
	}
	keyPresent := false
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY", "REFLECTION_API_KEY", "POOLSIDE_API_KEY"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			keyPresent = true
		}
	}
	if !keyPresent {
		t.Fatal("live RPC check blocked: no supported provider API key in environment")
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
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, strings.NewReader(input), &out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := checkLiveRPCReply(out.Bytes()); err != nil {
		t.Fatal(err)
	}
}

// Do not echo raw provider responses or diagnostics into CI logs.
func checkLiveRPCReply(output []byte) error {
	var started, settled bool
	var runID string
	var reply strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		var rec struct {
			ID      string
			Type    string
			Command string
			Success bool
			Error   json.RawMessage
			RunID   string `json:"run_id"`
			Data    struct {
				Disposition, Delta, Status string
				RunID                      string `json:"run_id"`
				StopReason                 string `json:"stop_reason"`
			}
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return errors.New("invalid live RPC frame")
		}
		if settled || len(rec.Error) != 0 || rec.Type == "agent_error" {
			return errors.New("unexpected trailing frame or provider error during live RPC check")
		}
		if !started {
			if rec.Type != "response" || rec.ID != "live-1" || rec.Command != "prompt" || !rec.Success || rec.Data.Disposition != "started" || rec.Data.RunID == "" {
				return errors.New("missing live RPC prompt acknowledgment")
			}
			runID = rec.Data.RunID
			started = true
			continue
		}
		if rec.RunID != runID {
			return errors.New("unrelated live RPC event")
		}
		switch rec.Type {
		case "message_update":
			reply.WriteString(rec.Data.Delta)
		case "agent_settled":
			if rec.Data.Status != "completed" || rec.Data.StopReason != string(engine.StopEndTurn) {
				return errors.New("live RPC prompt ended without completing")
			}
			settled = true
		case "thinking_update", "usage":
		default:
			return errors.New("unexpected event during live RPC check")
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !settled || strings.TrimSpace(reply.String()) != "RPC_OK" {
		return errors.New("live RPC prompt did not settle with the requested answer")
	}
	return nil
}

func TestCheckLiveRPCReply(t *testing.T) {
	start := `{"type":"response","id":"live-1","command":"prompt","success":true,"data":{"disposition":"started","run_id":"r1"}}` + "\n"
	answer := `{"type":"message_update","run_id":"r1","data":{"delta":"RPC_"}}` + "\n" + `{"type":"message_update","run_id":"r1","data":{"delta":"OK"}}` + "\n"
	end := `{"type":"agent_settled","run_id":"r1","data":{"status":"completed","stop_reason":"end_turn"}}` + "\n"
	if err := checkLiveRPCReply([]byte(start + answer + end)); err != nil {
		t.Fatal(err)
	}
	for name, frames := range map[string]string{
		"error then settled": start + answer + `{"type":"agent_error","error":{"message":"private detail"}}` + "\n" + end,
		"empty":              start + end, "missing start": answer + end, "missing end": start + answer,
		"cancelled after reply": start + answer + strings.Replace(end, "completed", "cancelled", 1),
		"cut off reply":         start + answer + strings.Replace(end, "end_turn", "max_tokens", 1),
		"wrong run":             start + strings.Replace(answer, "r1", "r2", 1) + end,
		"wrong text":            start + strings.Replace(answer, "RPC_", "WRONG_", 1) + end,
		"unrelated response":    strings.Replace(start, "live-1", "other", 1) + answer + end,
		"unexpected tool":       start + `{"type":"tool_call","run_id":"r1"}` + "\n" + answer + end,
		"trailing error":        start + answer + end + `{"type":"agent_error"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkLiveRPCReply([]byte(frames)); err == nil || strings.Contains(err.Error(), "private detail") {
				t.Fatalf("bad verdict: %v", err)
			}
		})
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
