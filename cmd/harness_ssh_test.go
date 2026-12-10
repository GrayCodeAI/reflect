//go:build linux

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/sshworkspace"
)

func TestSSHWorkspaceProfileBindsOnlyRemoteTools(t *testing.T) {
	if os.Getenv("REFLECT_PROFILE_SSH_HELPER") == "1" {
		h, c, err := sshworkspace.OpenHelper(os.Getenv("REFLECT_TEST_REMOTE_ROOT"), true, false)
		if err == nil {
			err = sshworkspace.Serve(context.Background(), os.Stdin, os.Stdout, h)
			_ = c.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	local, remote, transport := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "ssh")
	t.Setenv("REFLECT_SSH_HOST", "dev-checkout")
	t.Setenv("REFLECT_TEST_REMOTE_ROOT", remote)
	t.Setenv("REFLECT_TEST_BINARY", os.Args[0])
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("PATH", transport+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(transport, "ssh"), []byte("#!/bin/sh\nexport REFLECT_PROFILE_SSH_HELPER=1\nexec \"$REFLECT_TEST_BINARY\" -test.run=^TestSSHWorkspaceProfileBindsOnlyRemoteTools$\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remote, "README"), []byte("remote checkout"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README"), []byte("local checkout"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(local)
	prev := mountedHarness.Swap(nil)
	priorName := harnessProfile
	harnessProfile = ""
	t.Cleanup(func() { mountedHarness.Store(prev); harnessProfile = priorName })
	err := withNativeHarness(nil, func() error {
		plan, err := resolveHarnessPlan()
		if err != nil {
			return err
		}
		mountedHarness.Store(&plan)
		reg, err := registryForWorkspace(plan, reflectconfig.Settings{}, local)
		if err != nil {
			return err
		}
		if n := reg.ModelVisibleNames(); !slices.Equal(n, []string{"RemoteList", "RemoteRead", "RemoteWrite"}) {
			t.Fatalf("unexpected model-visible tools: %v", n)
		}
		for _, name := range []string{"Bash", "Read", "Write", "Agent", "RemoteRun", "RunCode"} {
			if _, ok := reg.Get(name); ok {
				t.Fatalf("unavailable capability %s is registered", name)
			}
		}
		s := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "", reg, false)
		enabled := true
		if err := configureSessionStartup(s, reflectconfig.Settings{AutoCommit: &enabled}); err != nil {
			return err
		}
		if s.AutoCommit() || s.LifecycleSvc().Pipeline().FileMentionDetector != nil || s.LifecycleSvc().Pipeline().LintLoop.Enabled || s.LifecycleSvc().Pipeline().TestLoop.Enabled {
			t.Fatal("SSH session retained local workspace automation")
		}
		// Semi-auto (the former Basic read-auto behavior's surviving
		// neighbor): reads auto-approve, remote writes still ask.
		s.PermSvc().SetAutonomy(safety.AutonomySemiAuto)
		s.SetPermissionFn(func(r safety.PermissionRequest) { r.Response <- false })
		if allowed, reason := s.PermSvc().CheckTool(t.Context(), safety.ToolCallInfo{Name: "RemoteRead", Args: map[string]any{"path": "README"}}); !allowed {
			t.Fatalf("ordinary read denied: %s", reason)
		}
		if allowed, _ := s.PermSvc().CheckTool(t.Context(), safety.ToolCallInfo{Name: "RemoteWrite", Args: map[string]any{"path": "README"}}); allowed {
			t.Fatal("semi-auto mode granted a remote write")
		}
		read, ok := reg.Get("RemoteRead")
		if !ok {
			t.Fatal("missing remote read")
		}
		raw, err := read.Execute(t.Context(), json.RawMessage(`{"path":"README"}`))
		if err != nil {
			return err
		}
		var res sshworkspace.Result
		if json.Unmarshal([]byte(raw), &res) != nil || res.Text != "remote checkout" {
			t.Fatalf("lookup used wrong checkout: %s", raw)
		}
		if err := s.SetWorkMode(engine.WorkModeReview); err != nil {
			return err
		}
		if !reg.IsModelVisible("RemoteRead") || reg.IsModelVisible("RemoteWrite") {
			t.Fatal("review mode failed to filter remote effects")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type availableRemoteTestCaller struct{ args []string }

func (c *availableRemoteTestCaller) Call(_ context.Context, op string, in sshworkspace.Input) (sshworkspace.Result, error) {
	if op == "hello" {
		return sshworkspace.Result{CanRun: true}, nil
	}
	if op != "run" {
		return sshworkspace.Result{}, fmt.Errorf("unexpected operation %s", op)
	}
	c.args = in.Argv
	code := 7
	return sshworkspace.Result{Text: "remote diagnostic", ExitCode: &code}, nil
}

func TestSSHProfilePublishesSandboxedProcess(t *testing.T) {
	channel := &availableRemoteTestCaller{}
	hello, err := channel.Call(t.Context(), "hello", sshworkspace.Input{})
	set := remoteToolSet(channel, hello)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, candidate := range set {
		if candidate.Name() == "RemoteWrite" {
			t.Fatal("published a disabled write handler")
		}
		if candidate.Name() != "RemoteRun" {
			continue
		}
		got, err := candidate.Execute(t.Context(), json.RawMessage(`{"argv":["my-command","one;literal"]}`))
		if err != nil || !slices.Equal(channel.args, []string{"my-command", "one;literal"}) {
			t.Fatalf("command args %v, result %s, %v", channel.args, got, err)
		}
		var reply sshworkspace.Result
		if json.Unmarshal([]byte(got), &reply) != nil || reply.ExitCode == nil || *reply.ExitCode != 7 {
			t.Fatalf("process exit status: %s", got)
		}
		found = true
	}
	if !found {
		t.Fatal("sandbox probe succeeded but tool was unavailable")
	}
}
