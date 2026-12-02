package commandservice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

type invocation struct {
	Request request
	Args    []string
	Dir     string
}

// The test binary doubles as a real provider subprocess on every Go platform.
func TestServiceProcess(t *testing.T) {
	dir := os.Getenv("REFLECT_TEST_COMMAND_SERVICE")
	if dir == "" {
		return
	}
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil || req.Version != 1 {
		t.Fatalf("invalid input: %+v, %v", req, err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(invocation{req, os.Args[3:], cwd})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, req.Phase+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	switch req.Phase + ":" + os.Getenv("REFLECT_TEST_SERVICE_MODE") {
	case "start:malformed":
		fmt.Print("{} []")
	case "start:failure":
		_, _ = fmt.Fprint(os.Stderr, "failed after start")
		os.Exit(2)
	case "start:overflow":
		_, _ = io.WriteString(os.Stdout, strings.Repeat("x", maxOutput+1))
	case "start:long-stderr":
		_, _ = io.WriteString(os.Stderr, strings.Repeat("x", maxDiagnostic+1))
	case "stop:bad-stop":
		_, _ = fmt.Fprint(os.Stderr, "stop failed")
		os.Exit(2)
	default:
		if req.Phase == "start" {
			fmt.Print(`{"message":"ready"}`)
		}
	}
	os.Exit(0)
}

func subprocessSpec(t *testing.T, stopping bool) (dir string, spec services.Spec) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("REFLECT_TEST_COMMAND_SERVICE", dir)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := []string{"-test.run=^TestServiceProcess$", "--", "two words"}
	var stop []string
	if stopping {
		stop = []string{"-test.run=^TestServiceProcess$", "--", "on stop"}
	}
	return dir, services.Spec{ID: "worker", Requires: []string{"origin"}, Config: json.RawMessage(`{"limit":3}`), Start: Factory(binary, start, []string{"origin"}, stop)}
}

func loadInvocation(t *testing.T, dir, phase string) invocation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, phase+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var called invocation
	if err := json.Unmarshal(data, &called); err != nil {
		t.Fatal(err)
	}
	return called
}

func originValue(value any) services.Spec {
	return services.Spec{ID: "origin", Start: func(context.Context, *services.Scope) (any, error) { return value, nil }}
}

func TestServiceProcessReceivesBindingsAndStopsAfterCancellation(t *testing.T) {
	dir, worker := subprocessSpec(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	observer := services.Spec{ID: "observer", Requires: []string{"worker"}, Start: func(_ context.Context, s *services.Scope) (any, error) {
		value, ok := s.Lookup("worker")
		if !ok {
			t.Fatal("missing worker value")
		}
		raw, ok := value.(json.RawMessage)
		if !ok || string(raw) != `{"message":"ready"}` {
			t.Fatalf("wrong service value: %v", value)
		}
		raw[0] = 'x'
		return nil, nil
	}}
	graph, err := services.Mount(ctx, []services.Spec{worker, observer, originValue("local")})
	if err != nil {
		t.Fatal(err)
	}
	start := loadInvocation(t, dir, "start")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if start.Request.Version != 1 || start.Request.Phase != "start" || string(start.Request.Config) != `{"limit":3}` || string(start.Request.Dependencies["origin"]) != `"local"` || start.Request.Value != nil || !slices.Equal(start.Args, []string{"two words"}) || start.Dir != filepath.Dir(binary) {
		t.Fatalf("start = %+v", start)
	}
	cancel()
	if err := graph.Close(); err != nil {
		t.Fatal(err)
	}
	stop := loadInvocation(t, dir, "stop")
	if stop.Request.Phase != "stop" || string(stop.Request.Config) != string(start.Request.Config) || string(stop.Request.Dependencies["origin"]) != `"local"` || string(stop.Request.Value) != `{"message":"ready"}` || !slices.Equal(stop.Args, []string{"on stop"}) {
		t.Fatalf("stop = %+v", stop)
	}
}

func TestPartialStartupRunsStopWithNull(t *testing.T) {
	for _, mode := range []string{"failure", "malformed", "overflow", "long-stderr"} {
		t.Run(mode, func(t *testing.T) {
			dir, worker := subprocessSpec(t, true)
			t.Setenv("REFLECT_TEST_SERVICE_MODE", mode)
			graph, err := services.Mount(t.Context(), []services.Spec{worker, originValue(true)})
			if graph != nil || err == nil || len(err.Error()) > maxDiagnostic+256 {
				t.Fatalf("expected bounded failure, got %v", err)
			}
			stop := loadInvocation(t, dir, "stop")
			if string(stop.Request.Value) != "null" {
				t.Fatalf("failed startup value: %s", stop.Request.Value)
			}
		})
	}
}

func TestServicePreflightAndTeardownErrors(t *testing.T) {
	dir, worker := subprocessSpec(t, true)
	if _, err := services.Mount(t.Context(), []services.Spec{worker, originValue(make(chan int))}); err == nil || !strings.Contains(err.Error(), "encode dependency") {
		t.Fatalf("accepted non-JSON dependency: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("process ran before validation: %v, %v", entries, err)
	}
	t.Setenv("REFLECT_TEST_SERVICE_MODE", "bad-stop")
	graph, err := services.Mount(t.Context(), []services.Spec{worker, originValue(1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := graph.Close(); err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("expected teardown error: %v", err)
	}
}

func TestOptionalStopArgumentList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell script")
	}
	script := filepath.Join(t.TempDir(), "service")
	contents := `#!/bin/sh
if [ "$#" -eq 0 ]; then
	cat > "$REFLECT_TEST_STOP_PATH"
else
	printf 'true'
fi
`
	if err := os.WriteFile(script, []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "stopped")
	t.Setenv("REFLECT_TEST_STOP_PATH", path)
	for _, stop := range [][]string{nil, {}} {
		graph, err := services.Mount(t.Context(), []services.Spec{{ID: "probe", Start: Factory(script, []string{"start"}, nil, stop)}})
		if err != nil {
			t.Fatal(err)
		}
		if err := graph.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if stop == nil {
			if !os.IsNotExist(err) {
				t.Fatalf("absent stop_args ran cleanup: %q, %v", data, err)
			}
		} else if err != nil || !strings.Contains(string(data), `"phase":"stop"`) || !strings.Contains(string(data), `"value":true`) {
			t.Fatalf("empty stop_args omitted cleanup: %q, %v", data, err)
		}
	}
}
