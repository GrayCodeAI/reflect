package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/harness"
)

// The child runs the example's actual launcher through the public SDK. Two
// test plugins expose its generated prompt and record startup and disposal.
func launchWithTrace(path string) error {
	trace := harness.Plugin{Name: "service.trace", Service: func(_ context.Context, scope *harness.ServiceScope) (any, error) {
		if err := os.WriteFile(path, []byte("started"), 0o600); err != nil {
			return nil, err
		}
		return true, scope.OnClose(func() error { return os.WriteFile(path, []byte("closed"), 0o600) })
	}}
	echoPrompt := harness.Plugin{Name: "loop.echo-prompt", Loop: func(_ context.Context, session *harness.Session, out chan<- harness.StreamEvent) {
		prompt := session.Persistence().System()
		session.AddAssistant(prompt)
		out <- harness.StreamEvent{Type: "content", Content: prompt}
		out <- harness.StreamEvent{Type: "done"}
	}}
	return harness.Run(append(plugins(), trace, echoPrompt)...)
}

func TestNativeServicePromptLauncher(t *testing.T) {
	if trace := os.Getenv("REFLECT_TEST_SERVICE_TRACE"); trace != "" {
		// The first two arguments select this Go test and end its flags.
		os.Args = append(os.Args[:1], os.Args[3:]...)
		if err := launchWithTrace(trace); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	tmp := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(tmp, "trace")
	t.Setenv("REFLECT_TEST_SERVICE_TRACE", trace)
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(tmp, "config"))
	t.Setenv("REFLECT_STATE_DIR", filepath.Join(tmp, "state"))
	t.Setenv("REFLECT_CACHE_DIR", filepath.Join(tmp, "cache"))
	patch := filepath.Join(tmp, "profile.json")
	const configured = `{"plugins":[{"id":"prompt","plugin":"prompt.greeting"},{"id":"example.greeting","plugin":"service.greeting","config":{"text":"An exact service greeting."}},{"id":"example.trace","plugin":"service.trace"},{"id":"loop","plugin":"loop.echo-prompt"}]}`
	if err := os.WriteFile(patch, []byte(configured), 0o600); err != nil {
		t.Fatal(err)
	}
	// Results are read from stdout only: Reflect may print advisories on stderr,
	// such as the untrusted GitHub event notice when CI runs for a pull request.
	run := func(args ...string) ([]byte, []byte, error) {
		command := exec.CommandContext(t.Context(), executable, append([]string{"-test.run=^TestNativeServicePromptLauncher$", "--", "--profile", "offline", "--patch", patch}, args...)...)
		command.Dir = tmp
		var stderr bytes.Buffer
		command.Stderr = &stderr
		out, err := command.Output()
		return out, stderr.Bytes(), err
	}
	tree, _, err := run("--dump-config")
	if err != nil || !json.Valid(tree) || !strings.Contains(string(tree), "example.greeting") {
		t.Fatalf("invalid tree: %v\n%s", err, tree)
	}
	if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspection started a service: %v", err)
	}
	reply, stderr, err := run("exec", "--ephemeral", "--json", "Hello")
	if err != nil {
		t.Fatalf("exec: %v\n%s%s", err, reply, stderr)
	}
	var result struct{ Response string }
	if err := json.Unmarshal(reply, &result); err != nil || result.Response != "An exact service greeting." {
		t.Fatalf("prompt did not consume configured service: %v\n%s%s", err, reply, stderr)
	}
	contents, err := os.ReadFile(trace)
	if err != nil || string(contents) != "closed" {
		t.Fatalf("execution did not close its service: %q, %v", contents, err)
	}
	err = os.WriteFile(patch, []byte(`{"plugins":[{"id":"prompt","plugin":"prompt.greeting"}]}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, missing, err := run("exec", "--ephemeral", "Hello")
	if err == nil || !strings.Contains(string(missing), "example.greeting") {
		t.Fatalf("missing dependency: %v\n%s", err, missing)
	}
}
