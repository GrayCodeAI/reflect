package appverify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeServices(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".reflect")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "services.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestLoadServicesYAML(t *testing.T) {
	root := writeServices(t, `
services:
  - name: api
    command: ["go", "run", "./cmd/api"]
    build_command: ["go", "build", "./..."]
    readiness_url: "http://127.0.0.1:8080/healthz"
    readiness_log: "listening on"
    timeout_seconds: 30
  - name: worker
    command: python3 worker.py --fast
    readiness_log: "READY-NOW"
`)
	if !HasServicesConfig(root) {
		t.Fatal("HasServicesConfig false for declared file")
	}
	svcs, err := LoadServices(root)
	if err != nil {
		t.Fatalf("LoadServices: %v", err)
	}
	if len(svcs) != 2 {
		t.Fatalf("services = %+v", svcs)
	}
	if svcs[0].Name != "api" || strings.Join(svcs[0].Command, " ") != "go run ./cmd/api" {
		t.Fatalf("api service = %+v", svcs[0])
	}
	if strings.Join(svcs[1].Command, " ") != "python3 worker.py --fast" {
		t.Fatalf("string command must split on whitespace, got %v", svcs[1].Command)
	}

	r := RecipeFromService(svcs[0])
	if r.SmokeKind != SmokeHTTP || r.SmokeTarget() != "http://127.0.0.1:8080/healthz" {
		t.Fatalf("recipe target = %q kind %q", r.SmokeTarget(), r.SmokeKind)
	}
	if strings.Join(r.Build, " ") != "go build ./..." || r.ReadinessLog != "listening on" {
		t.Fatalf("recipe build/log = %v %q", r.Build, r.ReadinessLog)
	}

	// Log-only service: log readiness, no HTTP target.
	r2 := RecipeFromService(svcs[1])
	if r2.SmokeTarget() != "" || r2.ReadinessLog != "READY-NOW" {
		t.Fatalf("log-only recipe = target %q log %q", r2.SmokeTarget(), r2.ReadinessLog)
	}

	// Named pick + unknown-name error.
	picked, err := PickService(svcs, "worker")
	if err != nil || picked.Name != "worker" {
		t.Fatalf("PickService worker = %+v, %v", picked, err)
	}
	if _, err := PickService(svcs, "nope"); err == nil {
		t.Fatal("unknown service name must error, not silently fall back")
	}
}

func TestLoadServicesMissingAndInvalid(t *testing.T) {
	if _, err := LoadServices(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("missing file err = %v, want IsNotExist", err)
	}
	// Port out of range.
	root := writeServices(t, "services:\n  - command: [\"./app\"]\n    port: 70000\n")
	if _, err := LoadServices(root); err == nil {
		t.Fatal("out-of-range port must error")
	}
	// No command.
	root = writeServices(t, "services:\n  - name: app\n    port: 8080\n")
	if _, err := LoadServices(root); err == nil {
		t.Fatal("service without command must error")
	}
	// Credential-bearing readiness URL is dropped, port fallback applies.
	root = writeServices(t, "services:\n  - command: [\"./app\"]\n    port: 9090\n    readiness_url: \"http://user:pass@127.0.0.1:9090/\"\n")
	svcs, err := LoadServices(root)
	if err != nil {
		t.Fatal(err)
	}
	if svcs[0].ReadinessURL != "" {
		t.Fatalf("credential URL must be sanitized away, got %q", svcs[0].ReadinessURL)
	}
	if got := RecipeFromService(svcs[0]).SmokeTarget(); got != "http://127.0.0.1:9090/" {
		t.Fatalf("port fallback target = %q", got)
	}
}

func TestNormalizeSmokeURL(t *testing.T) {
	r, err := Normalize([]byte(`{"ecosystem":"go","smokeKind":"http","start":["go","run","."],"smokeUrl":"http://127.0.0.1:3000/health"}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.SmokeTarget() != "http://127.0.0.1:3000/health" {
		t.Fatalf("SmokeTarget = %q", r.SmokeTarget())
	}
	// Non-HTTP scheme dropped.
	r, err = Normalize([]byte(`{"ecosystem":"go","start":["go","run","."],"smokeUrl":"ftp://127.0.0.1/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.SmokeURL != "" {
		t.Fatalf("ftp SmokeURL must be dropped, got %q", r.SmokeURL)
	}
}
