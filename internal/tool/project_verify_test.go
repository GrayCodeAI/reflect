package tool

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectVerifyDetectsStacks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := (ProjectVerifyTool{}).Execute(testCtx(), mustProjectJSON(map[string]interface{}{"action": "detect", "path": dir}))
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(out, `"go"`) || !strings.Contains(out, `"go.mod"`) {
		t.Fatalf("detection output = %s", out)
	}
}

func TestProjectVerifyRejectsUnknownAction(t *testing.T) {
	_, err := (ProjectVerifyTool{}).Execute(testCtx(), json.RawMessage(`{"action":"unknown"}`))
	if err == nil || !strings.Contains(err.Error(), "unsupported action") {
		t.Fatalf("unknown action error = %v", err)
	}
}

func TestProjectVerifySkipsMissingNodeScripts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"start":"node ."}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"test", "build"} {
		out, err := (ProjectVerifyTool{}).Execute(testCtx(), mustProjectJSON(map[string]interface{}{"action": action, "path": dir}))
		var report struct{ Results []verificationResult }
		if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Results) != 1 || report.Results[0].Status != "skipped" || report.Results[0].ExitCode != -1 {
			t.Fatalf("%s: %v %s", action, err, out)
		}
	}
}

func TestProjectVerifyRejectsEmptyAndFailedRuns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	for _, output := range []string{"# tests 0", "1 failed"} {
		check := verificationCommand{action: "test", bin: "sh", args: []string{"-c", "echo password=secretvalue; echo '" + output + "'"}}
		r := runVerificationCommand(t.Context(), t.TempDir(), check, 5*time.Second)
		if r.Status != "failed" || r.ExitCode != 0 || r.Error == "" || strings.Contains(r.Output, "secretvalue") {
			t.Fatalf("verification=%+v", r)
		}
	}
}

func TestProjectVerifyDetectsUnformattedFiles(t *testing.T) {
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Skip("requires gofmt")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "parser.go"), []byte("package parser\nfunc bad( ){}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runVerificationCommand(t.Context(), dir, verificationCommand{action: "format", bin: "gofmt", args: []string{"-l", "parser.go"}}, 10*time.Second)
	if r.Status != "failed" || r.ExitCode != 0 || !strings.Contains(r.Output, "parser.go") {
		t.Fatalf("format=%+v", r)
	}
}

func TestBoundedCommandOutputCapsNoisyChecks(t *testing.T) {
	var output boundedCommandOutput
	input := bytes.Repeat([]byte("x"), verificationOutputLimit+1)
	if written, err := output.Write(input); err != nil || written != len(input) {
		t.Fatalf("Write() = (%d, %v), want all input accepted", written, err)
	}
	if !output.Truncated() {
		t.Fatal("expected noisy output to be marked truncated")
	}
	if len(output.String()) != verificationOutputLimit {
		t.Fatalf("output length = %d, want %d", len(output.String()), verificationOutputLimit)
	}
}

func mustProjectJSON(v interface{}) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
