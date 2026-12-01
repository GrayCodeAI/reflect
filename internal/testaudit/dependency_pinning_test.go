package testaudit

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// CI dependency pinning invariants: every tool that CI downloads must be
// pinned so a compromised registry or module proxy cannot inject code into
// the pipeline. OpenSSF Scorecard's Pinned-Dependencies check enforces the
// same rules on the default branch; these tests keep PRs from regressing
// them before Scorecard runs.

// `go install pkg` with no @version resolves from the branch head of the
// module proxy and is not reproducible.
var unpinnedGoInstall = regexp.MustCompile(`\bgo\s+(?:install|get)\s+([\w./~@-]+)`)

// `npm install <pkg>` without a lockfile installs whatever the registry
// serves today; only `npm ci` against a committed package-lock.json is
// reproducible (npm ci verifies the integrity hashes).
var unpinnedNpmInstall = regexp.MustCompile(`\bnpm\s+(?:install|i)(?:\s|$)`)

type workflow struct {
	Jobs map[string]struct {
		Steps []struct {
			Run string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func workflowRunScripts(t *testing.T) map[string][]string {
	t.Helper()
	dir := filepath.Join(repoRoot(t), ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}
	scripts := map[string][]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read workflow %s: %v", e.Name(), err)
		}
		var wf workflow
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("parse workflow %s: %v", e.Name(), err)
		}
		for _, job := range wf.Jobs {
			for _, step := range job.Steps {
				if strings.TrimSpace(step.Run) != "" {
					scripts[e.Name()] = append(scripts[e.Name()], step.Run)
				}
			}
		}
	}
	return scripts
}

func TestWorkflowGoInstallsAreVersionPinned(t *testing.T) {
	for name, scripts := range workflowRunScripts(t) {
		for _, script := range scripts {
			for _, line := range strings.Split(script, "\n") {
				m := unpinnedGoInstall.FindStringSubmatch(line)
				if m == nil {
					continue
				}
				// `go install ./...`, `go get github.com/...@v1.2.3` and
				// local package paths are fine; only bare module paths are not.
				pkg := m[1]
				if strings.HasPrefix(pkg, ".") || strings.Contains(pkg, "@") {
					continue
				}
				if !strings.Contains(strings.SplitN(pkg, "/", 2)[0], ".") {
					continue
				}
				t.Errorf("%s: `go get/install %s` is not version-pinned; add @vX.Y.Z", name, pkg)
			}
		}
	}
}

func TestWorkflowNpmInstallsUseLockfile(t *testing.T) {
	for name, scripts := range workflowRunScripts(t) {
		for _, script := range scripts {
			if unpinnedNpmInstall.MatchString(script) && !strings.Contains(script, "npm ci") {
				t.Errorf("%s: npm install step is not lockfile-based; use `npm ci` against .github/ci-tools/package-lock.json", name)
			}
		}
	}
}

func TestCiToolsLockfileIsCommitted(t *testing.T) {
	root := repoRoot(t)
	lock, err := os.ReadFile(filepath.Join(root, ".github", "ci-tools", "package-lock.json"))
	if err != nil {
		t.Fatalf("read .github/ci-tools/package-lock.json: %v", err)
	}
	if !strings.Contains(string(lock), "\"integrity\"") {
		t.Error("package-lock.json has no integrity hashes; regenerate it with npm install --package-lock-only")
	}
	manifest, err := os.ReadFile(filepath.Join(root, ".github", "ci-tools", "package.json"))
	if err != nil {
		t.Fatalf("read .github/ci-tools/package.json: %v", err)
	}
	for _, tool := range []string{"markdownlint-cli2", "@redocly/cli"} {
		if !strings.Contains(string(manifest), tool) {
			t.Errorf(".github/ci-tools/package.json is missing %s; the markdown and api-reference jobs run it from there", tool)
		}
	}
}
