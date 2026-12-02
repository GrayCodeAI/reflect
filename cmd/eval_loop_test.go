package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalLoopSmokeSavesGradedTrial(t *testing.T) {
	dir := t.TempDir()
	cmd := newEvalLoopCmd()
	cmd.SetArgs([]string{"--smoke", "--artifacts-dir", dir})
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("smoke: %v\n%s", err, stdout.Bytes())
	}
	var summary evalLoopSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Passed != 1 || len(summary.Trials) != 1 || summary.Requested != 1 || summary.Failed+summary.Errors != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	trial := summary.Trials[0]
	if trial.Task != "normalize-label" || trial.Provider != "scripted" || trial.Status != "passed" || trial.CostUSD != 0 || !trial.TokensEstimated || trial.TaskHash == "" || trial.ReproHash == "" {
		t.Fatalf("unexpected trial: %+v", trial)
	}
	for _, path := range []string{trial.CasePath, trial.TranscriptPath, trial.EventsPath, filepath.Join(summary.Artifacts, "summary.json"), filepath.Join(summary.Artifacts, trial.Task, "result.json")} {
		data, err := os.ReadFile(path)
		if err != nil || !json.Valid(data) {
			t.Fatalf("expected JSON artifact in %s: %v", path, err)
		}
	}
	if filepath.Ext(trial.SourcePath) == ".go" {
		t.Fatal("submitted code would be picked up by go test ./... in an artifact parent")
	}
	source, err := os.ReadFile(trial.SourcePath)
	if err != nil || !bytes.Contains(source, []byte("ToLower")) {
		t.Fatalf("submitted code: %q, %v", source, err)
	}
}

func TestEvalLoopReportsDeadline(t *testing.T) {
	cmd := newEvalLoopCmd()
	cmd.SetArgs([]string{"--smoke", "--timeout", "1ns", "--artifacts-dir", t.TempDir()})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SilenceUsage = true
	if err := cmd.ExecuteContext(context.Background()); err == nil {
		t.Fatal("expired run succeeded")
	}
	var summary evalLoopSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Errors != 1 || !strings.Contains(summary.Trials[0].Detail, "deadline") {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}
