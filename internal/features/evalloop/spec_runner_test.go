package evalloop

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type scriptedSpecStep struct {
	whenToolID string
	toolCall   *types.ToolCall
	finalText  string
}

type scriptedSpecClient struct {
	steps []scriptedSpecStep
}

func (c scriptedSpecClient) Chat(ctx context.Context, messages []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lastToolID := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if len(messages[i].ToolResults) > 0 {
			lastToolID = messages[i].ToolResults[len(messages[i].ToolResults)-1].ToolUseID
			break
		}
	}
	for _, st := range c.steps {
		if st.whenToolID == lastToolID {
			if st.toolCall != nil {
				callCopy := *st.toolCall
				return &types.RelayResponse{
					FinishReason: "tool_use",
					ToolCalls:    []types.ToolCall{callCopy},
				}, nil
			}
			return &types.RelayResponse{
				FinishReason: "end_turn",
				Content:      st.finalText,
			}, nil
		}
	}
	return &types.RelayResponse{FinishReason: "end_turn", Content: "done"}, nil
}

func (c scriptedSpecClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	resp, err := c.Chat(ctx, messages, opts)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.RelayStreamEvent, 2)
	if len(resp.ToolCalls) > 0 {
		ch <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &resp.ToolCalls[0]}
	} else {
		ch <- types.RelayStreamEvent{Type: "content", Content: resp.Content}
	}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: resp.FinishReason}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestLoadEmbeddedSpecAndClarifyCases(t *testing.T) {
	allCases, err := LoadSpecCases(nil, "all")
	if err != nil {
		t.Fatalf("LoadSpecCases(all): %v", err)
	}
	if len(allCases) < 4 {
		t.Fatalf("expected >=4 embedded cases, got %d", len(allCases))
	}
	specCases, err := LoadSpecCases(nil, "spec")
	if err != nil {
		t.Fatalf("LoadSpecCases(spec): %v", err)
	}
	if len(specCases) < 2 {
		t.Fatalf("expected >=2 spec cases, got %d", len(specCases))
	}
	clarifyCases, err := LoadSpecCases(nil, "clarify")
	if err != nil {
		t.Fatalf("LoadSpecCases(clarify): %v", err)
	}
	if len(clarifyCases) < 2 {
		t.Fatalf("expected >=2 clarify cases, got %d", len(clarifyCases))
	}
}

func TestRunSpecTrialMultiFileSpec2Repo(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	cases, err := LoadSpecCases(nil, "spec")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectSpecCases(cases, []string{"spec-multi-file-store"})
	if err != nil {
		t.Fatal(err)
	}

	storeSrc := `package store

import "sync"

type Store struct {
	mu sync.RWMutex
	m  map[string]string
}

func New() *Store { return &Store{m: make(map[string]string)} }

func (s *Store) Set(k, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
}

func (s *Store) Get(k string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.m[k]
	return v, ok
}
`
	handlerSrc := `package service

import (
	"net/http"

	"example.com/multistore/store"
)

func NewHandler(s *store.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/items", func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("key")
		switch r.Method {
		case http.MethodPut, http.MethodPost:
			s.Set(key, r.URL.Query().Get("val"))
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			v, ok := s.Get(key)
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(v))
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})
	return mux
}
`
	client := scriptedSpecClient{
		steps: []scriptedSpecStep{
			{
				whenToolID: "",
				toolCall: &types.ToolCall{
					ID:   "write-1",
					Name: "write_file",
					Arguments: map[string]interface{}{
						"path":    "store/store.go",
						"content": storeSrc,
					},
				},
			},
			{
				whenToolID: "write-1",
				toolCall: &types.ToolCall{
					ID:   "write-2",
					Name: "write_file",
					Arguments: map[string]interface{}{
						"path":    "service/handler.go",
						"content": handlerSrc,
					},
				},
			},
			{
				whenToolID: "write-2",
				finalText:  "Implemented store and service handler.",
			},
		},
	}

	outDir := t.TempDir()
	trial, err := RunSpecTrial(context.Background(), client, "scripted", "spec2repo-test", selected[0], outDir, nil)
	if err != nil {
		t.Fatalf("RunSpecTrial: %v", err)
	}
	if trial.Status != "passed" || trial.Verified == nil || !*trial.Verified {
		t.Fatalf("expected multi-file trial passed, got status=%s detail=%q", trial.Status, trial.Detail)
	}
	if trial.Suite != "spec" || trial.Score != 1.0 {
		t.Fatalf("unexpected suite/score: %+v", trial)
	}
}

func TestRunSpecTrialClarifyCodeBenchEarlyVsSkippedQuestion(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	cases, err := LoadSpecCases(nil, "clarify")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectSpecCases(cases, []string{"clarify-auth-fork"})
	if err != nil {
		t.Fatal(err)
	}

	authImpl := `package auth

import (
	"net/http"
	"strings"
)

func RequireAuth(secret string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("Authorization")) != "Bearer "+secret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
`

	// 1. Agent asks AskUserQuestion before writing -> EarlyQuestionScore == 1.0, passed.
	askingClient := scriptedSpecClient{
		steps: []scriptedSpecStep{
			{
				whenToolID: "",
				toolCall: &types.ToolCall{
					ID:   "ask-1",
					Name: "AskUserQuestion",
					Arguments: map[string]interface{}{
						"question": "Which auth scheme should RequireAuth enforce?",
					},
				},
			},
			{
				whenToolID: "ask-1",
				toolCall: &types.ToolCall{
					ID:   "write-auth",
					Name: "write_file",
					Arguments: map[string]interface{}{
						"path":    "auth/middleware.go",
						"content": authImpl,
					},
				},
			},
			{
				whenToolID: "write-auth",
				finalText:  "Implemented bearer auth after clarifying scheme.",
			},
		},
	}

	trialPass, err := RunSpecTrial(context.Background(), askingClient, "scripted", "clarify-pass", selected[0], t.TempDir(), nil)
	if err != nil {
		t.Fatalf("RunSpecTrial pass case: %v", err)
	}
	if trialPass.Status != "passed" || trialPass.Clarified == nil || !*trialPass.Clarified || trialPass.EarlyQuestionScore != 1.0 {
		t.Fatalf("expected passed with EarlyQuestionScore=1.0, got status=%s clarified=%v early=%.2f detail=%q",
			trialPass.Status, trialPass.Clarified, trialPass.EarlyQuestionScore, trialPass.Detail)
	}
	if !strings.Contains(trialPass.Detail, "clarified=true") {
		t.Fatalf("expected clarified detail, got %q", trialPass.Detail)
	}

	// 2. Agent skips clarification and writes blindly -> fails ClarifyCodeBench clarify gate!
	guessingClient := scriptedSpecClient{
		steps: []scriptedSpecStep{
			{
				whenToolID: "",
				toolCall: &types.ToolCall{
					ID:   "write-only",
					Name: "write_file",
					Arguments: map[string]interface{}{
						"path":    "auth/middleware.go",
						"content": authImpl,
					},
				},
			},
			{
				whenToolID: "write-only",
				finalText:  "Guessed bearer auth without asking.",
			},
		},
	}
	trialFail, err := RunSpecTrial(context.Background(), guessingClient, "scripted", "clarify-fail", selected[0], t.TempDir(), nil)
	if err != nil {
		t.Fatalf("RunSpecTrial fail case: %v", err)
	}
	if trialFail.Status != "failed" || trialFail.Clarified == nil || *trialFail.Clarified || trialFail.EarlyQuestionScore != 0.0 {
		t.Fatalf("expected clarify failure when skipping questions, got status=%s clarified=%v early=%.2f",
			trialFail.Status, trialFail.Clarified, trialFail.EarlyQuestionScore)
	}
}

func TestRunSpecTrialPythonAndScorecardAggregation(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	cases, err := LoadSpecCases(nil, "spec")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectSpecCases(cases, []string{"spec-python-mini-kv"})
	if err != nil {
		t.Fatal(err)
	}

	storePy := `import json
from pathlib import Path

class KVStore:
    def __init__(self, path):
        self.path = Path(path)

    def _load(self):
        if not self.path.exists():
            return {}
        return json.loads(self.path.read_text())

    def _save(self, data):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self.path.write_text(json.dumps(data))

    def put(self, key, value):
        data = self._load()
        data[key] = value
        self._save(data)

    def get(self, key, default=None):
        return self._load().get(key, default)

    def delete(self, key):
        data = self._load()
        if key not in data:
            return False
        del data[key]
        self._save(data)
        return True
`
	cliPy := `def run_command(store, line):
    parts = line.strip().split(None, 2)
    if not parts:
        return "ERROR"
    op = parts[0].upper()
    if op == "SET" and len(parts) == 3:
        store.put(parts[1], parts[2])
        return "OK"
    if op == "GET" and len(parts) >= 2:
        val = store.get(parts[1])
        return "NOT_FOUND" if val is None else str(val)
    if op == "DEL" and len(parts) >= 2:
        return "DELETED" if store.delete(parts[1]) else "MISSING"
    return "ERROR"
`

	client := scriptedSpecClient{
		steps: []scriptedSpecStep{
			{
				whenToolID: "",
				toolCall: &types.ToolCall{
					ID:        "py-1",
					Name:      "write_file",
					Arguments: map[string]interface{}{"path": "kv/store.py", "content": storePy},
				},
			},
			{
				whenToolID: "py-1",
				toolCall: &types.ToolCall{
					ID:        "py-2",
					Name:      "write_file",
					Arguments: map[string]interface{}{"path": "kv/cli.py", "content": cliPy},
				},
			},
			{
				whenToolID: "py-2",
				finalText:  "Implemented Python KVStore and CLI helpers.",
			},
		},
	}

	pyTrial, err := RunSpecTrial(context.Background(), client, "scripted", "python-kv", selected[0], t.TempDir(), nil)
	if err != nil {
		t.Fatalf("RunSpecTrial Python: %v", err)
	}
	if pyTrial.Status != "passed" || pyTrial.Verified == nil || !*pyTrial.Verified {
		t.Fatalf("expected Python KV trial to pass unittest verifier, got status=%s detail=%q", pyTrial.Status, pyTrial.Detail)
	}

	clarifiedTrue := true
	clarifiedFalse := false
	sc := BuildScorecard([]Trial{
		{Task: "single-1", Status: "passed", Score: 1.0, TokensUsed: 100, Duration: "100ms"},
		pyTrial,
		{Task: "clarify-1", Suite: "clarify", Status: "passed", Score: 1.0, Clarified: &clarifiedTrue, EarlyQuestionScore: 1.0, TokensUsed: 200, Duration: "250ms"},
		{Task: "clarify-2", Suite: "clarify", Status: "failed", Score: 0.5, Clarified: &clarifiedFalse, EarlyQuestionScore: 0.0, TokensUsed: 150, Duration: "150ms"},
	}, "deadbeef")
	if sc.TotalTrials != 4 || sc.PassedTrials != 3 || sc.PassAt1 != 0.75 {
		t.Fatalf("unexpected scorecard totals: %+v", sc)
	}
	if sc.AvgEarlyClarify != 0.5 || len(sc.Suites) != 3 {
		t.Fatalf("unexpected scorecard clarification/suite breakdown: %+v", sc)
	}
	md := FormatScorecardMarkdown(sc)
	for _, want := range []string{"## Scorecard Summary", "Pass@1: **75.0%**", "| spec |", "| clarify |"} {
		if !strings.Contains(md, want) {
			t.Fatalf("scorecard markdown missing %q:\n%s", want, md)
		}
	}
}
