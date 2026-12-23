package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
)

func TestAgentTool_NoContext(t *testing.T) {
	_, err := AgentTool{}.Execute(context.Background(), json.RawMessage(`{"prompt":"hi"}`))
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected 'not configured' error, got %v", err)
	}
}

func TestAgentTool_NoSpawnFn(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{})
	_, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":"hi"}`))
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected 'not configured' error, got %v", err)
	}
}

func TestAgentTool_Success(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			return agentcontracts.SpawnResult{
				Status: agentcontracts.StatusCompleted,
				Output: "done:" + req.Prompt,
			}, nil
		},
	})
	out, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":"task1"}`))
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Agent      string `json:"agent"`
		Status     string `json:"status"`
		Summary    string `json:"summary"`
		FullOutput string `json:"full_output"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("expected JSON envelope, got parse error: %v", err)
	}
	if env.FullOutput != "done:task1" {
		t.Fatalf("unexpected envelope: %s", out)
	}
}

func TestAgentTool_TypedPlan(t *testing.T) {
	var gotType string
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			n, err := req.Normalize()
			if err != nil {
				return agentcontracts.SpawnResult{}, err
			}
			gotType = string(n.SubagentType)
			return agentcontracts.SpawnResult{Status: agentcontracts.StatusCompleted, Output: "plan"}, nil
		},
	})
	_, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":"design API","subagent_type":"plan"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gotType != string(agentcontracts.TypePlan) {
		t.Fatalf("subagent_type=%q want plan", gotType)
	}
}

func TestAgentTool_EmptyPromptRejected(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, _ agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			t.Fatal("spawn should not be called")
			return agentcontracts.SpawnResult{}, nil
		},
	})
	_, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":""}`))
	if err == nil {
		t.Fatal("expected validation error for empty prompt")
	}
}

func TestMultiAgentTool_Success(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			return agentcontracts.SpawnResult{Output: "result:" + req.Prompt}, nil
		},
	})
	out, err := MultiAgentTool{}.Execute(ctx, json.RawMessage(`{"tasks":["a","b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var envelopes []json.RawMessage
	if err := json.Unmarshal([]byte(out), &envelopes); err != nil {
		t.Fatalf("expected JSON array, got parse error: %v", err)
	}
	if len(envelopes) != 2 {
		t.Fatalf("expected 2 envelopes, got %d", len(envelopes))
	}
	if !strings.Contains(out, "result:a") || !strings.Contains(out, "result:b") {
		t.Fatalf("missing results in output: %s", out)
	}
}

func TestMultiAgentTool_TypedTasks(t *testing.T) {
	seen := make(map[string]bool)
	var mu sync.Mutex
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			n, _ := req.Normalize()
			mu.Lock()
			seen[string(n.SubagentType)] = true
			mu.Unlock()
			return agentcontracts.SpawnResult{Output: "ok"}, nil
		},
	})
	payload := `{"tasks":[{"prompt":"research","subagent_type":"explore"},{"prompt":"build","subagent_type":"general"}]}`
	if _, err := (MultiAgentTool{}).Execute(ctx, json.RawMessage(payload)); err != nil {
		t.Fatal(err)
	}
	if !seen["explore"] || !seen["general-purpose"] {
		t.Fatalf("types seen=%v want explore and general-purpose", seen)
	}
}

func TestMultiAgentTool_PartialError(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			if req.Prompt == "fail" {
				return agentcontracts.SpawnResult{}, fmt.Errorf("boom")
			}
			return agentcontracts.SpawnResult{Output: "ok"}, nil
		},
	})
	out, err := MultiAgentTool{}.Execute(ctx, json.RawMessage(`{"tasks":["pass","fail"]}`))
	if err != nil {
		t.Fatalf("expected nil error for partial failure, got %v", err)
	}
	if !strings.Contains(out, "ok") || !strings.Contains(out, "boom") {
		t.Fatalf("expected both success and error in output: %s", out)
	}
}

func TestAgentAndMultiAgent_ChildSessionEnvelope(t *testing.T) {
	ctx := WithToolContext(context.Background(), &ToolContext{
		AgentSpawnFn: func(_ context.Context, req agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			return agentcontracts.SpawnResult{
				SubagentID:     "child-abc",
				ChildSessionID: "child-abc",
				Status:         agentcontracts.StatusCompleted,
				Output:         "done:" + req.Description,
				WorktreePath:   "/tmp/wt-abc",
				WorktreeBranch: "feat/char-a",
				WorktreeKept:   true,
			}, nil
		},
	})

	out, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":"build char A","description":"Char A","subagent_type":"general-purpose","isolation":"worktree","branch":"feat/char-a"}`))
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Agent          string `json:"agent"`
		ChildSessionID string `json:"child_session_id"`
		WorktreePath   string `json:"worktree_path"`
		WorktreeBranch string `json:"worktree_branch"`
		WorktreeKept   bool   `json:"worktree_kept"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal Agent envelope: %v", err)
	}
	if env.ChildSessionID != "child-abc" || env.WorktreePath != "/tmp/wt-abc" || env.WorktreeBranch != "feat/char-a" || !env.WorktreeKept {
		t.Fatalf("unexpected Agent envelope: %+v", env)
	}

	multiOut, err := MultiAgentTool{}.Execute(ctx, json.RawMessage(`{"tasks":[{"prompt":"A","description":"Char A","subagent_type":"general-purpose","isolation":"worktree"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(multiOut, `"child_session_id":"child-abc"`) || !strings.Contains(multiOut, `"worktree_branch":"feat/char-a"`) {
		t.Fatalf("unexpected MultiAgent envelope: %s", multiOut)
	}
}

// Looking up a background sub-agent that failed must not present it as done.
func TestAgentTool_LookupReportsFailure(t *testing.T) {
	ctx := WithToolContext(t.Context(), &ToolContext{
		BackgroundManager: NewBackgroundAgentManager(),
		AgentSpawnFn: func(context.Context, agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			return agentcontracts.SpawnResult{Output: "half an answer"}, errors.New("provider unavailable")
		},
	})
	var env struct {
		Agent      string `json:"agent"`
		Status     string `json:"status"`
		FullOutput string `json:"full_output"`
	}
	run := func(input string) {
		t.Helper()
		out, err := AgentTool{}.Execute(ctx, json.RawMessage(input))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("parse %q: %v", out, err)
		}
	}
	run(`{"prompt":"find the bug","run_in_background":true}`)
	id := env.Agent
	GetToolContext(ctx).BackgroundManager.WaitForResults(5 * time.Second)
	run(fmt.Sprintf(`{"agent_id":%q}`, id))
	if env.Status != "failed" || !strings.Contains(env.FullOutput, "provider unavailable") || !strings.Contains(env.FullOutput, "half an answer") {
		t.Fatalf("failed sub-agent reported as %q: %q", env.Status, env.FullOutput)
	}
}

// When a sub-agent fails, the model needs what it found so far and the place of
// its unfinished work.
func TestAgentTools_FailureKeepsPartialWork(t *testing.T) {
	ctx := WithToolContext(t.Context(), &ToolContext{
		AgentSpawnFn: func(context.Context, agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
			return agentcontracts.SpawnResult{
				Status: agentcontracts.StatusFailed, Output: "half an answer", WorktreePath: "/work/fix", WorktreeKept: true,
			}, context.DeadlineExceeded
		},
	})
	out, err := AgentTool{}.Execute(ctx, json.RawMessage(`{"prompt":"fix it"}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v", err)
	}
	all, err := MultiAgentTool{}.Execute(ctx, json.RawMessage(`{"tasks":["fix it"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for tool, out := range map[string]string{"Agent": out, "MultiAgent": all} {
		if !strings.Contains(out, "half an answer") || !strings.Contains(out, "/work/fix") {
			t.Errorf("%s returned %q", tool, out)
		}
	}
}
