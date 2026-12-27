package testrunner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectGo(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range checks {
		if c.ID == "go.test" {
			found = true
			if c.Kind != KindTest || c.Framework != FrameworkGo {
				t.Fatalf("go.test check wrong: %+v", c)
			}
		}
	}
	if !found {
		t.Fatalf("go.test not detected: %+v", checks)
	}
}

func TestDetectGoLint(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range checks {
		if c.ID == "go.vet" {
			found = true
			if c.Kind != KindLint || c.Framework != FrameworkGo {
				t.Fatalf("go.vet check wrong: %+v", c)
			}
			if strings.Join(c.Command, " ") != "go vet ./..." {
				t.Fatalf("go.vet command = %v", c.Command)
			}
		}
	}
	if !found {
		t.Fatalf("go.vet (cheap Go lint) not detected: %+v", checks)
	}
}

func TestDetectNodeScripts(t *testing.T) {
	root := t.TempDir()
	pkg := `{"scripts":{"test":"vitest run","typecheck":"tsc --noEmit","lint":"eslint ."}}`
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "package-lock.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range checks {
		ids = append(ids, c.ID)
	}
	for _, want := range []string{"npm.test", "npm.typecheck", "npm.lint"} {
		if !contains(ids, want) {
			t.Fatalf("missing %s in %v", want, ids)
		}
	}
}

func TestDetectRejectsNonDir(t *testing.T) {
	if _, err := Detect(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected error for missing root")
	}
}

func TestParseGoSummary(t *testing.T) {
	out := `=== RUN   TestOne
--- PASS: TestOne (0.00s)
=== RUN   TestTwo
--- FAIL: TestTwo (0.00s)
    foo_test.go:12: expected x got y
ok  	example.com/pkg
FAIL`
	check := Check{Framework: FrameworkGo}
	summary := ParseSummary(check, out, "")
	if summary == nil {
		t.Fatal("expected summary")
	}
	if summary.Passed != 1 || summary.Failed != 1 {
		t.Fatalf("passed=%d failed=%d", summary.Passed, summary.Failed)
	}
	if len(summary.Failures) != 1 || summary.Failures[0].Name != "TestTwo" {
		t.Fatalf("failures = %+v", summary.Failures)
	}
	if summary.Failures[0].File != "foo_test.go:12" {
		t.Fatalf("failure file = %q", summary.Failures[0].File)
	}
}

func TestParseCargoSummary(t *testing.T) {
	out := `test add ... ok
test sub ... FAILED
test ignored_test ... ignored
`
	check := Check{Framework: FrameworkCargo}
	summary := ParseSummary(check, out, "")
	if summary == nil {
		t.Fatal("expected summary")
	}
	if summary.Passed != 1 || summary.Failed != 1 || summary.Skipped != 1 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestParseSummaryEmptyIsNil(t *testing.T) {
	if ParseSummary(Check{Framework: FrameworkGo}, "", "") != nil {
		t.Fatal("expected nil for empty output")
	}
}

func TestParseNodeSummaryCounts(t *testing.T) {
	out := `not ok 1 - broke
1..3
# tests 3
# pass 2
# fail 1`
	summary := ParseSummary(Check{Framework: FrameworkNode}, out, "")
	if summary == nil {
		t.Fatal("expected summary")
	}
	if summary.Passed != 2 || summary.Failed != 1 || summary.Total != 3 || len(summary.Failures) == 0 {
		t.Fatalf("summary = %+v", summary)
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func TestEmptySuiteDetection(t *testing.T) {
	for _, tc := range []struct {
		framework Framework
		output    string
		empty     bool
	}{
		{FrameworkGo, "? pkg [no test files]", true},
		{FrameworkGo, "ok pkg 0.05s [no tests to run]", true},
		{FrameworkGo, "? pkg [no test files]\nok other 0.05s", false},
		{FrameworkGo, "=== RUN TestX\n--- SKIP: TestX", true},
		{FrameworkCargo, "test result: ok. 0 passed; 0 failed; 0 ignored", true},
		{FrameworkCargo, "test result: ok. 1 passed; 0 failed; 0 ignored\ntest result: ok. 0 passed; 0 failed; 0 ignored", false},
		{FrameworkNode, "No tests found, exiting with code 0", true},
		{FrameworkNode, "Tests: 0 total", true},
		{FrameworkBun, "0 pass\n0 fail\nRan 0 tests across 0 files", true},
		{FrameworkPytest, "collected 0 items\n===== no tests ran in 0.1s =====", true},
		{FrameworkNode, "ok 1 - parser # SKIP\n# pass 0\n# skipped 1", true},
		{FrameworkNode, "ok 1 - parser # SKIP\nok 2 - lexer\n# pass 1\n# skipped 1", false},
		{FrameworkNode, "no tests found\n5 passed", false},
		{FrameworkNode, "", false},
	} {
		check := Check{Framework: tc.framework, Kind: KindTest}
		if got := NoTests(check, tc.output, ParseSummary(check, tc.output, "")); got != tc.empty {
			t.Errorf("NoTests(%q)=%v", tc.output, got)
		}
	}
}

func TestDetectMalformedManifestReportsFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Detect(dir); err == nil || !strings.Contains(err.Error(), "package.json") {
		t.Fatalf("error=%v", err)
	}
}

func TestDetectRejectsSpecialAndOversizedManifests(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "package.json")
	if err := os.Mkdir(manifest, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Detect(dir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("non-regular file: %v", err)
	}
	dir = t.TempDir()
	path := filepath.Join(dir, "pyproject.toml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 5<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := Detect(dir); err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("oversized manifest: %v", err)
	}
}

func TestDetectPinnedManagerAndPythonFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for name, contents := range map[string]string{
		"package.json": `{"packageManager":"npm@11.0.0","scripts":{"test":"node --test"}}`,
		"bun.lock":     "",
		"pytest.ini":   "[pytest]",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checks, err := Detect(dir)
	if err != nil || len(checks) != 2 || checks[0].Command[0] != "npm" || checks[1].Command[0] != "python3" {
		t.Fatalf("checks = %+v, err = %v", checks, err)
	}
}
