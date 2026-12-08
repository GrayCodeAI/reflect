//go:build linux

package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Run each command with an entirely fresh Cobra tree, client, record and model.
func TestHeadlessWorkspaceColdResume(t *testing.T) {
	if input := os.Getenv("REFLECT_FRESH_EXEC_ARGS"); input != "" {
		var args []string
		if err := json.Unmarshal([]byte(input), &args); err != nil {
			t.Fatal(err)
		}
		rootCmd.SetArgs(args)
		if err := Execute(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("REFLECT_SSH_HOST", "dev-checkout")
	remote, local, other, bin := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("REFLECT_TEST_REMOTE_ROOT", remote)
	t.Setenv("REFLECT_TEST_BINARY", os.Args[0])
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	trace := filepath.Join(bin, "calls")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "ssh"), "#!/bin/sh\nexport REFLECT_PROFILE_SSH_HELPER=1\nexec \"$REFLECT_TEST_BINARY\" -test.run=^TestSSHWorkspaceProfileBindsOnlyRemoteTools$\n")
	write(filepath.Join(bin, "model"), "#!/bin/sh\ncat >> calls\nprintf '\\n' >> calls\nprintf '%s' '{\"text\":\"fixture reply\"}'\n")
	patchdir := filepath.Join(storage.ConfigDir(), "harness")
	if err := os.MkdirAll(patchdir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(patchdir, "patch.json"), fmt.Sprintf(`{"plugins":[{"id":"model","plugin":"model.command","config":{"model":"fixture","executable":%q}},{"id":"loop","plugin":"loop.chat"}]}`, filepath.Join(bin, "model")))
	calls := func() int { b, _ := os.ReadFile(trace); return bytes.Count(b, []byte("\n")) }
	run := func(t *testing.T, wantError string, args ...string) ExecResult {
		t.Helper()
		before := calls()
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		proc := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHeadlessWorkspaceColdResume$")
		proc.Env = append(os.Environ(), "REFLECT_FRESH_EXEC_ARGS="+string(data))
		proc.Dir = local
		var stderr bytes.Buffer
		proc.Stderr = &stderr
		out, err := proc.Output()
		if wantError != "" {
			var failure *exec.ExitError
			if !errors.As(err, &failure) || !strings.Contains(stderr.String(), wantError) || calls() != before {
				t.Fatalf("%v: %v, stderr %s, model calls %d -> %d", args, err, stderr.String(), before, calls())
			}
			return ExecResult{}
		}
		if err != nil {
			t.Fatalf("%v: %s (%v)", args, stderr.String(), err)
		}
		var result ExecResult
		if err := json.Unmarshal(out, &result); err != nil || result.SessionID == "" || result.Response != "fixture reply" || calls() != before+1 {
			t.Fatalf("%v: %s, %v, calls %d -> %d", args, out, err, before, calls())
		}
		return result
	}
	load := func(t *testing.T, id string) *session.Session {
		t.Helper()
		s, err := session.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, backend := range []string{"jsonl", "sqlite", "generations"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("REFLECT_SESSION_BACKEND", backend)
			id, child := "remote-"+backend, "fork-"+backend
			got := run(t, "", "--profile", "ssh", "--session-id", id, "--tools", "", "--output-format", "json", "first")
			s := load(t, id)
			if got.SessionID != id || s.RemoteWorkspace == nil || s.RemoteWorkspace.Host != "dev-checkout" || len(s.RemoteWorkspace.Root) != 64 || s.CWD != remote || s.WorkMode != "act" {
				t.Fatalf("fresh remote: %+v", s)
			}
			s.WorkMode, s.SpentUSD = "review", 1.25
			if err := session.Save(s); err != nil {
				t.Fatal(err)
			}
			got = run(t, "", "--profile", "ssh", "exec", "--session-id", id, "--json", "second")
			s = load(t, id)
			if got.SessionID != id || s.WorkMode != "review" || s.SpentUSD < 1.25 || s.CWD != remote || len(s.Messages) != 4 {
				t.Fatalf("cold resume: %+v", s)
			}
			got = run(t, "", "--profile", "ssh", "--resume", id, "--fork-session", "--session-id", child, "--output-format", "json", "third")
			fork := load(t, child)
			if got.SessionID != child || *fork.RemoteWorkspace != *s.RemoteWorkspace || fork.WorkMode != "review" || fork.SpentUSD < s.SpentUSD || len(fork.Messages) != 6 || len(load(t, id).Messages) != 4 {
				t.Fatalf("fork: %+v", fork)
			}
			t.Setenv("REFLECT_SSH_HOST", "other-alias")
			run(t, "different workspace", "--profile", "ssh", "--resume", id, "--fork-session", "--session-id", child+"-wrong", "never")
			if _, err := session.Load(child + "-wrong"); !errors.Is(err, session.ErrNotFound) {
				t.Fatalf("created rejected fork: %v", err)
			}
			t.Setenv("REFLECT_SSH_HOST", "dev-checkout")
			t.Setenv("REFLECT_TEST_REMOTE_ROOT", other)
			run(t, "different workspace", "--profile", "ssh", "exec", "-s", child, "never")
			t.Setenv("REFLECT_TEST_REMOTE_ROOT", remote)
			run(t, "different workspace", "--profile", "minimal", "exec", "-s", id, "never")
			// --continue selects the most recent conversation for this checkout: the fork.
			got = run(t, "", "--profile", "ssh", "exec", "--continue", "--output-format", "json", "fourth")
			if got.SessionID != child || len(load(t, child).Messages) != 8 || len(load(t, id).Messages) != 4 {
				t.Fatalf("unexpected latest: %+v", got)
			}
		})
	}
	for _, name := range []string{"acp", "web"} {
		run(t, "disabled by harness profile", "--profile", "ssh", name)
	}
	// Unlike acp and web, the daemon stays available under the SSH profile.
	helpArgs, err := json.Marshal([]string{"--profile", "ssh", "daemon", "--help"})
	if err != nil {
		t.Fatal(err)
	}
	help := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHeadlessWorkspaceColdResume$")
	help.Env = append(os.Environ(), "REFLECT_FRESH_EXEC_ARGS="+string(helpArgs))
	help.Dir = local
	if out, err := help.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("background HTTP server")) {
		t.Fatalf("daemon help under ssh profile: %v: %s", err, out)
	}
	// A pre-pin local transcript still resumes in its original working directory.
	legacy := &session.Session{ID: "legacy-local", CWD: other, Messages: []session.Message{{Role: "user", Content: "prior"}}}
	if err := session.Save(legacy); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(other, "prompt.txt"), "resolved-in-original-checkout")
	got := run(t, "", "--profile", "minimal", "--system-prompt-file", "prompt.txt", "exec", "--session-id", legacy.ID, "--json", "next")
	observed, err := os.ReadFile(trace)
	if err != nil || !bytes.Contains(observed, []byte("resolved-in-original-checkout")) {
		t.Fatalf("model did not use saved local working directory: %v", err)
	}
	if s := load(t, got.SessionID); s.CWD != other || s.RemoteWorkspace != nil || len(s.Messages) != 3 {
		t.Fatalf("legacy local: %+v", s)
	}
	run(t, "different workspace", "--profile", "ssh", "exec", "--session-id", legacy.ID, "never")
}
