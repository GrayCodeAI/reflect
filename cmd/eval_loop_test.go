package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/features/evalloop"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/provider/commandmodel"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestEvalLoopSmokeSavesGradedTrial(t *testing.T) {
	t.Setenv("REFLECT_PROFILE", "offline")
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
	catalog, err := evalloop.LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Passed != 1 || len(summary.Trials) != 1 || summary.Requested != 1 || summary.Failed+summary.Errors != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if summary.Cases != len(catalog) {
		t.Fatalf("summary cases = %d, want catalog size %d (requested=%d)", summary.Cases, len(catalog), summary.Requested)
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

func TestEvalLoopListIncludesCaseCount(t *testing.T) {
	catalog, err := evalloop.LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := newEvalLoopCmd()
	cmd.SetArgs([]string{"--list"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("list: %v\n%s", err, out.Bytes())
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != len(catalog)+1 {
		t.Fatalf("list lines = %d, want %d cases + count line:\n%s", len(lines), len(catalog), out.String())
	}
	if want := fmt.Sprintf("# %d cases", len(catalog)); lines[len(lines)-1] != want {
		t.Fatalf("list count line = %q, want %q", lines[len(lines)-1], want)
	}
	for _, c := range catalog {
		if !strings.Contains(out.String(), c.ID+"\t"+c.Prompt+"\n") {
			t.Fatalf("list missing case %q:\n%s", c.ID, out.String())
		}
	}
	for _, id := range []string{"clamp-int", "parse-cents", "window-sums", "count-words", "run-length"} {
		if !strings.Contains(out.String(), id+"\t") {
			t.Fatalf("list missing expanded case %q:\n%s", id, out.String())
		}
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

// The test binary doubles as a local model program. Its response reports the
// actual prompt and tool schemas supplied by the session.
func TestEvalLoopCommandModelHelper(t *testing.T) {
	if os.Getenv("REFLECT_EVAL_MODEL_HELPER") != "1" {
		return
	}
	var req struct {
		System string            `json:"system"`
		Tools  []types.RelayTool `json:"tools"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		t.Fatalf("decode evaluation request: %v", err)
	}
	var names []string
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
	}
	reply := map[string]string{"text": strings.Join(names, ",") + "|" + req.System}
	if err := json.NewEncoder(os.Stdout).Encode(reply); err != nil {
		t.Fatalf("encode model response: %v", err)
	}
	os.Exit(0)
}

func TestEvalLoopRunsSelectedHarness(t *testing.T) {
	ambient := t.TempDir()
	storage.SetTestDirs(t, ambient)
	t.Setenv("REFLECT_EVAL_MODEL_HELPER", "1")
	t.Setenv("REFLECT_PROFILE", "eval-read")
	old := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(old) })
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	modelConfig, err := json.Marshal(commandmodel.Config{
		Executable: executable, Model: "probe", Args: []string{"-test.run=^TestEvalLoopCommandModelHelper$"},
	})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	layer := profile.Layer{Plugins: []profile.Binding{
		{ID: "model", Plugin: "model.command", Config: modelConfig},
		{ID: "prompt", Plugin: "prompt.text", Config: json.RawMessage(`{"text":"Profile evaluation marker."}`)},
		{ID: "tool.Write", Enabled: &off},
	}}
	profiles := filepath.Join(storage.ConfigDir(), "harness", "profiles")
	if err := os.MkdirAll(profiles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := evalloop.SaveJSON(filepath.Join(profiles, "eval-read.json"), layer); err != nil {
		t.Fatal(err)
	}
	run := func() evalloop.Trial {
		t.Helper()
		cmd := newEvalLoopCmd()
		cmd.SetArgs([]string{"--prompt", "Check the trial", "--artifacts-dir", t.TempDir()})
		var output bytes.Buffer
		cmd.SetOut(&output)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("run: %v\n%s", err, output.Bytes())
		}
		var trial evalloop.Trial
		if err := json.Unmarshal(output.Bytes(), &trial); err != nil {
			t.Fatal(err)
		}
		return trial
	}
	command := run()
	if command.Provider != "command" || command.Model != "probe" || !strings.HasPrefix(command.Output, "read_file|") || !strings.Contains(command.Output, "Profile evaluation marker.") {
		t.Fatalf("unexpected command trial: %+v", command)
	}
	var trialWorkspace string
	calls := 0
	gen := engine.HarnessPlugin{Name: "prompt.trial", Prompt: func(ctx context.Context, input engine.PromptContext) (string, error) {
		calls++
		trialWorkspace = input.Workspace
		cwd, err := os.Getwd()
		if err != nil || !input.Evaluation || !filepath.IsAbs(trialWorkspace) || trialWorkspace == cwd {
			t.Fatalf("expected private trial workspace: input=%+v cwd=%q err=%v", input, cwd, err)
		}
		entries, err := os.ReadDir(trialWorkspace)
		if err != nil || len(entries) != 0 {
			t.Fatalf("fresh ungraded workspace: %v, %v", entries, err)
		}
		return "Generated trial marker.", ctx.Err()
	}}
	layer.Plugins[1] = profile.Binding{ID: "prompt", Plugin: gen.Name}
	if err := evalloop.SaveJSON(filepath.Join(profiles, "eval-read.json"), layer); err != nil {
		t.Fatal(err)
	}
	if err := withNativeHarness([]engine.HarnessPlugin{gen}, func() error {
		trial := run()
		if trial.Output != "read_file|Generated trial marker." || calls != 1 {
			t.Fatalf("unexpected generated trial: %+v, calls=%d", trial, calls)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(trialWorkspace); !os.IsNotExist(err) {
		t.Fatalf("trial workspace survived cleanup: %v", err)
	}
	t.Setenv("REFLECT_PROFILE", "offline")
	offline := run()
	if offline.Provider != "offline" || offline.Model != "diagnostic" || offline.CostUSD != 0 || !strings.Contains(offline.Output, "0 tools") {
		t.Fatalf("unexpected offline trial: %+v", offline)
	}
}

func TestEvalLoopSuiteListAndFlagValidation(t *testing.T) {
	for _, suite := range []string{"spec", "clarify", "all"} {
		cmd := newEvalLoopCmd()
		cmd.SetArgs([]string{"--suite", suite, "--list"})
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("--suite %s --list failed: %v", suite, err)
		}
		text := out.String()
		switch suite {
		case "spec":
			if !strings.Contains(text, "spec-multi-file-store") || strings.Contains(text, "clarify-auth-fork") {
				t.Fatalf("unexpected spec suite list:\n%s", text)
			}
		case "clarify":
			if !strings.Contains(text, "clarify-auth-fork") || strings.Contains(text, "spec-multi-file-store") {
				t.Fatalf("unexpected clarify suite list:\n%s", text)
			}
		case "all":
			if !strings.Contains(text, "normalize-label") || !strings.Contains(text, "spec-multi-file-store") ||
				!strings.Contains(text, "clarify-auth-fork") || !strings.Contains(text, "spec-python-mini-kv") ||
				!strings.Contains(text, "clarify-python-rate-limiter") {
				t.Fatalf("unexpected all suite list:\n%s", text)
			}
		}
	}

	smokeScore := newEvalLoopCmd()
	smokeScore.SetArgs([]string{"--smoke", "--scorecard", "--artifacts-dir", t.TempDir()})
	var smokeOut bytes.Buffer
	smokeScore.SetOut(&smokeOut)
	if err := smokeScore.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("--smoke --scorecard failed: %v", err)
	}
	if !strings.Contains(smokeOut.String(), "## Scorecard Summary") || !strings.Contains(smokeOut.String(), "Pass@1:") {
		t.Fatalf("expected scorecard output on --smoke --scorecard, got:\n%s", smokeOut.String())
	}

	bad := newEvalLoopCmd()
	bad.SetArgs([]string{"--suite", "bogus", "--list"})
	if err := bad.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected error for unknown --suite")
	}
}
