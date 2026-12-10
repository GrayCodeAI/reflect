package evalloop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// runScriptedTrial runs the normalize-label smoke case through the real
// loop with the deterministic scripted client (no credentials, no agent
// model) and returns the trial directory.
func runScriptedTrial(t *testing.T) string {
	t.Helper()
	storage.SetTestDirs(t, t.TempDir())
	cases, err := LoadCases(nil)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectCases(cases, []string{"normalize-label"})
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	trial, err := RunTrial(context.Background(), NewScriptedClient(), "scripted", "normalize-label-v1", "", &selected[0], runDir, nil)
	if err != nil {
		t.Fatalf("run trial: %v", err)
	}
	if trial.Status != "passed" {
		t.Fatalf("scripted trial status = %q (%s), want passed", trial.Status, trial.Detail)
	}
	return filepath.Join(runDir, "normalize-label")
}

func TestTrialLayoutHarborStyle(t *testing.T) {
	dir := runScriptedTrial(t)
	for _, name := range []string{"config.json", "trajectory.json", "verifier-result.json", "result.json", "case.json", "transcript.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing trial file %s: %v", name, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "artifacts", "label.go"))
	if err != nil {
		t.Fatalf("missing artifacts/label.go: %v", err)
	}
	if !strings.Contains(string(data), "ToLower") {
		t.Fatalf("artifact should be the fixed source:\n%s", data)
	}

	trajData, _ := os.ReadFile(filepath.Join(dir, "trajectory.json"))
	traj, err := atif.Parse(trajData)
	if err != nil {
		t.Fatalf("trial trajectory must validate as ATIF: %v", err)
	}
	if traj.SchemaVersion != atif.PinnedVersion {
		t.Fatalf("trajectory version = %q, want %q", traj.SchemaVersion, atif.PinnedVersion)
	}

	var cfg TrialConfig
	cfgData, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if err := json.Unmarshal(cfgData, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "normalize-label-v1" || cfg.ATIFVersion != atif.PinnedVersion || cfg.TaskHash == "" {
		t.Fatalf("config must pin model/ATIF/task hash: %+v", cfg)
	}

	table := FormatResultsTable([]Trial{{Task: "normalize-label", Model: cfg.Model, Status: "passed", Score: 1}}, "abc123")
	if !strings.Contains(table, "normalize-label") || !strings.Contains(table, "abc123") {
		t.Fatalf("results table missing task/commit:\n%s", table)
	}
}

// TestRegradeWithoutAgent: regrading re-runs only the verifier on recorded
// artifacts. Untouched artifacts keep passing; a tampered artifact fails.
func TestRegradeWithoutAgent(t *testing.T) {
	dir := runScriptedTrial(t)

	again, err := RegradeTrial(context.Background(), dir)
	if err != nil {
		t.Fatalf("regrade untouched trial: %v", err)
	}
	if again.Status != "passed" || again.Score != 1 || len(again.Gates) != 1 || !again.Gates[0].Passed {
		t.Fatalf("regrade verdict = %+v, want pass with verifier gate", again)
	}
	verifierData, _ := os.ReadFile(filepath.Join(dir, "verifier-result.json"))
	if !strings.Contains(string(verifierData), `"regraded": true`) {
		t.Fatalf("verifier-result must record the regrade:\n%s", verifierData)
	}

	// Tamper: revert the fix in the recorded artifact only.
	artifact := filepath.Join(dir, "artifacts", "label.go")
	src, _ := os.ReadFile(artifact)
	tampered := strings.Replace(string(src), "ToLower", "ToUpper", 1)
	if tampered == string(src) {
		t.Fatal("tamper did not change the artifact")
	}
	if err := os.WriteFile(artifact, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	failed, err := RegradeTrial(context.Background(), dir)
	if err != nil {
		t.Fatalf("regrade tampered trial: %v", err)
	}
	if failed.Status != "failed" || failed.Score != 0 {
		t.Fatalf("tampered artifact must fail regrade, got %+v", failed)
	}
	verifierData, _ = os.ReadFile(filepath.Join(dir, "verifier-result.json"))
	if !strings.Contains(string(verifierData), `"artifact_changed": true`) {
		t.Fatalf("verifier-result must flag the changed artifact:\n%s", verifierData)
	}
}

func TestRegradeMissingArtifactsErrors(t *testing.T) {
	dir := runScriptedTrial(t)
	if err := os.RemoveAll(filepath.Join(dir, "artifacts")); err != nil {
		t.Fatal(err)
	}
	// Legacy <file>.txt remains, so salvage it too to prove the error path.
	if err := os.Remove(filepath.Join(dir, "label.go.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := RegradeTrial(context.Background(), dir); err == nil {
		t.Fatal("regrade without any recorded artifact must error, not pass")
	}
}
