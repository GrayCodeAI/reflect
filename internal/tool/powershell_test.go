package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestPowerShellTool_EmptyCommand(t *testing.T) {
	ps := PowerShellTool{}
	_, err := ps.Execute(context.Background(), json.RawMessage(`{"command":""}`))
	if err == nil {
		t.Fatal("expected error for empty command")
	}
}

func TestPowerShellTool_DestructiveBlocked(t *testing.T) {
	ps := PowerShellTool{}
	_, err := ps.Execute(context.Background(), json.RawMessage(`{"command":"rm -rf /"}`))
	if err == nil || err.Error() != "command blocked: contains a destructive pattern" {
		t.Fatalf("expected destructive block error, got: %v", err)
	}
}

func TestPowerShellTool_DestructiveCmdletBlocked(t *testing.T) {
	ps := PowerShellTool{}
	_, err := ps.Execute(context.Background(), json.RawMessage(`{"command":"Remove-Item -Recurse ./build"}`))
	if err == nil || err.Error() != "command blocked: contains a destructive pattern" {
		t.Fatalf("expected destructive cmdlet block, got: %v", err)
	}
}

func TestPowerShellTool_SuspiciousBlocked(t *testing.T) {
	ps := PowerShellTool{}
	_, err := ps.Execute(context.Background(), json.RawMessage(`{"command":"eval bad"}`))
	if err == nil || err.Error() != "command blocked: flagged as suspicious" {
		t.Fatalf("expected suspicious block error, got: %v", err)
	}
}

func TestPowerShellTool_InvocationBlocked(t *testing.T) {
	ps := PowerShellTool{}
	_, err := ps.Execute(context.Background(), json.RawMessage(`{"command":"Invoke-Expression 'Get-ChildItem'"}`))
	if err == nil || err.Error() != "command blocked: flagged as suspicious" {
		t.Fatalf("expected PowerShell code-evaluation block, got: %v", err)
	}
}

func TestPowerShellTool_Name(t *testing.T) {
	ps := PowerShellTool{}
	if ps.Name() != "PowerShell" {
		t.Fatalf("expected PowerShell, got %s", ps.Name())
	}
}

func TestPowerShellReportsWhatHappened(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	fakePowerShell(t)
	t.Setenv("ANTHROPIC_API_KEY", "made-up")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithToolContext(t.Context(), &ToolContext{WorkingDir: dir})
	run := func(command string, timeout time.Duration) (string, error) {
		input, _ := json.Marshal(PowerShellInput{Command: command, Timeout: timeout.Milliseconds()})
		return (PowerShellTool{}).Execute(ctx, input)
	}

	if out, err := run("echo 3 tests failed; exit 3", time.Minute); err == nil || out != "3 tests failed" {
		t.Errorf("failed command = %q, %v", out, err)
	}
	if out, err := run("pwd; echo key: $ANTHROPIC_API_KEY", time.Minute); err != nil || out != dir+"\nkey:" {
		t.Errorf("environment = %q, %v; want %s without the key", out, err, dir)
	}
	if out, err := run(`Get-Content C:\Users\me\.ssh\id_rsa`, time.Minute); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Errorf("credential file = %q, %v", out, err)
	}

	start := time.Now()
	out, err := run("echo started; { sleep 4; touch late; } | cat", time.Second)
	if err == nil || out != "started" {
		t.Errorf("command over its time = %q, %v", out, err)
	}
	time.Sleep(time.Until(start.Add(5 * time.Second)))
	if _, err := os.Stat(filepath.Join(dir, "late")); err == nil {
		t.Error("the command went on after its time")
	}
}
