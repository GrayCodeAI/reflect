package governance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestScopesForTool(t *testing.T) {
	scopes := ScopesForTool("Bash")
	if len(scopes) != 1 || scopes[0] != "bash" {
		t.Fatalf("expected bash scope, got %v", scopes)
	}
	scopes = ScopesForTool("Write")
	found := false
	for _, s := range scopes {
		if s == "filesystem_write" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected filesystem_write scope for Write, got %v", scopes)
	}
}

func TestPolicyDenyWinsOverProfileAllow(t *testing.T) {
	policy, err := BuildProfile("policy", Document{
		Version: 1,
		Capabilities: []Capability{
			{Scope: "bash", Action: ActionDeny},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := BuildProfile("profile", Document{
		Version: 1,
		Capabilities: []Capability{
			{Scope: "bash", Action: ActionAllow},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e := New()
	e.policy = policy
	e.SetProfile(profile)

	d := e.Evaluate("Bash", "rm -rf /")
	if d.Allowed {
		t.Fatalf("policy deny must beat profile allow: %+v", d)
	}
	if d.Source != "policy" {
		t.Fatalf("expected source=policy, got %q", d.Source)
	}
}

func TestProfileCanNarrowButNotExpand(t *testing.T) {
	policy, err := BuildProfile("policy", Document{
		Version: 1,
		Capabilities: []Capability{
			{Scope: "bash", Action: ActionAllow},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := BuildProfile("profile", Document{
		Version: 1,
		Capabilities: []Capability{
			{Scope: "bash", Action: ActionDeny, Pattern: "git push*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e := New()
	e.policy = policy
	e.SetProfile(profile)

	// Policy allows bash; profile denies git push specifically.
	if d := e.Evaluate("Bash", "git push origin main"); d.Allowed {
		t.Fatalf("profile deny must win: %+v", d)
	}
	// Profile silence must not expand what policy denied.
	if d := e.Evaluate("Bash", "echo hi"); !d.Allowed {
		t.Fatalf("allowed bash should pass: %+v", d)
	}
}

func TestFailClosedDeniesUngovernedTools(t *testing.T) {
	policy, err := BuildProfile("policy", Document{
		Version:    1,
		FailClosed: true,
		Capabilities: []Capability{
			{Scope: "bash", Action: ActionAllow},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := New()
	e.policy = policy

	if d := e.Evaluate("Bash", "echo hi"); !d.Allowed {
		t.Fatalf("bash is governed by allow: %+v", d)
	}
	// Network scope is not governed and the policy is fail-closed.
	if d := e.Evaluate("WebFetch", "example.com"); d.Allowed {
		t.Fatalf("fail-closed must deny ungoverned tool: %+v", d)
	}
}

func TestDeniedToolsFlatList(t *testing.T) {
	policy, err := BuildProfile("policy", Document{
		Version:     1,
		DeniedTools: []string{"Browser"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := New()
	e.policy = policy

	if d := e.Evaluate("Browser", ""); d.Allowed {
		t.Fatalf("denied_tools must block Browser: %+v", d)
	}
	if d := e.Evaluate("Bash", "echo hi"); !d.Allowed {
		t.Fatalf("unlisted tool should be unaffected: %+v", d)
	}
}

func TestLoadPolicyFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "security_policy.json")
	doc := `{"version":1,"fail_closed":true,"denied_tools":["Bash"]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	e := New()
	if err := e.LoadPolicy(path); err != nil {
		t.Fatal(err)
	}
	if d := e.Evaluate("Bash", ""); d.Allowed {
		t.Fatalf("expected Bash denied: %+v", d)
	}
}

func TestLoadPolicyMissingFilePreservesNotExistCause(t *testing.T) {
	e := New()
	err := e.LoadPolicy(filepath.Join(t.TempDir(), "missing-policy.json"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing policy error must preserve os.ErrNotExist, got %v", err)
	}
}

func TestLoadPolicyParseError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := New()
	if err := e.LoadPolicy(path); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestSensitivePathDenyFloor(t *testing.T) {
	policy, err := BuildProfile("policy", Document{
		Version: 1,
		Capabilities: []Capability{
			{Scope: "filesystem_write", Action: ActionAllow},
		},
		SensitivePaths: []string{".ssh/*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := New()
	e.policy = policy

	if d := e.Evaluate("Write", "~/.ssh/config"); d.Allowed {
		t.Fatalf("sensitive path must be denied even when write is allowed: %+v", d)
	}
	if d := e.Evaluate("Write", "src/main.go"); !d.Allowed {
		t.Fatalf("normal write should pass: %+v", d)
	}
}

// P1-11: a policy file that EXISTS but fails to load must deny
// (fail-closed), never fall open to "no policy".
func TestPolicyPresentButCorruptFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "security_policy.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := New()
	if err := e.LoadPolicy(path); err == nil {
		t.Fatal("expected load error for corrupt policy")
	}
	if failed, err := e.PolicyLoadFailed(); !failed || err == nil {
		t.Fatalf("PolicyLoadFailed = %v, %v; want true with error", failed, err)
	}
	for _, tool := range []string{"Bash", "Write", "WebFetch"} {
		d := e.Evaluate(tool, "anything")
		if d.Allowed {
			t.Fatalf("present-but-corrupt policy must deny %s (fail-closed): %+v", tool, d)
		}
		if d.Source != "policy" || d.Rule != "policy_load_failed" {
			t.Fatalf("decision = %+v, want source=policy rule=policy_load_failed", d)
		}
	}
}

// P1-11: an unsupported version is a present-but-unloadable policy too.
func TestPolicyUnsupportedVersionFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "security_policy.json")
	if err := os.WriteFile(path, []byte(`{"version":99,"capabilities":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e := New()
	if err := e.LoadPolicy(path); err == nil {
		t.Fatal("expected unsupported-version error")
	}
	if d := e.Evaluate("Bash", "echo hi"); d.Allowed {
		t.Fatalf("unsupported-version policy must deny: %+v", d)
	}
}

// P1-11: NO policy file is the documented no-ceiling default — tools pass
// through as unconfigured, preserving today's unmanaged behaviour.
func TestPolicyAbsentPassThrough(t *testing.T) {
	e := New()
	err := e.LoadPolicy(filepath.Join(t.TempDir(), "missing.json"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing policy err = %v, want os.ErrNotExist", err)
	}
	if failed, _ := e.PolicyLoadFailed(); failed {
		t.Fatal("absent policy must not enter the fail-closed state")
	}
	d := e.Evaluate("Bash", "echo hi")
	if !d.Allowed || d.Source != "unconfigured" {
		t.Fatalf("absent policy must pass through unconfigured: %+v", d)
	}
	// A fresh engine with no load attempt behaves identically.
	if d := New().Evaluate("Write", "x"); !d.Allowed {
		t.Fatalf("fresh engine must remain fail-open with no policy file: %+v", d)
	}
}

// P1-11: installing a valid policy clears the fail-closed state.
func TestValidPolicyClearsFailClosedState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "security_policy.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := New()
	if err := e.LoadPolicy(path); err == nil {
		t.Fatal("expected corrupt load error")
	}
	if d := e.Evaluate("Bash", "echo hi"); d.Allowed {
		t.Fatalf("expected deny while corrupt: %+v", d)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"denied_tools":["Browser"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadPolicy(path); err != nil {
		t.Fatalf("valid reload: %v", err)
	}
	if failed, _ := e.PolicyLoadFailed(); failed {
		t.Fatal("valid policy must clear fail-closed state")
	}
	if d := e.Evaluate("Bash", "echo hi"); !d.Allowed {
		t.Fatalf("valid open policy should allow Bash: %+v", d)
	}
	if d := e.Evaluate("Browser", ""); d.Allowed {
		t.Fatalf("valid policy deny list must still apply: %+v", d)
	}
}

func TestManagedPolicyPath(t *testing.T) {
	if ManagedPolicyPath() == "" {
		t.Fatal("expected a managed policy path")
	}
}

// A row that is not understood may be the one that forbids something. "Deny"
// used to be read as an allow, and an unknown scope was skipped.
func TestPolicyWithUnknownRowsIsRefused(t *testing.T) {
	for _, row := range []Capability{
		{Scope: "bash", Action: "Deny"},
		{Scope: "bash", Action: ""},
		{Scope: "filesystem", Action: ActionDeny},
	} {
		if _, err := BuildProfile("policy", Document{Version: 1, Capabilities: []Capability{row}}); err == nil {
			t.Errorf("a policy with %+v loads", row)
		}
	}
}

func TestPolicyKnowsToolsByAllTheirNames(t *testing.T) {
	policy := func(doc Document) *Engine {
		t.Helper()
		doc.Version = 1
		layer, err := BuildProfile("policy", doc)
		if err != nil {
			t.Fatal(err)
		}
		e := New()
		e.SetPolicy(layer)
		return e
	}
	mcp := policy(Document{Capabilities: []Capability{{Scope: "mcp", Action: ActionDeny}}})
	for _, tool := range []string{"mcp__linear__create_issue", "ReadMcpResourceTool"} {
		if mcp.Evaluate(tool, tool).Allowed {
			t.Errorf("the scope mcp doesn't cover %s", tool)
		}
	}
	if !mcp.Evaluate("Read", "a.go").Allowed {
		t.Error("the scope mcp covers Read")
	}
	flat := policy(Document{DeniedTools: []string{"web_fetch", "MCPTool"}})
	for _, tool := range []string{"WebFetch", "mcp__linear__create_issue"} {
		if flat.Evaluate(tool).Allowed {
			t.Errorf("denied_tools doesn't cover %s", tool)
		}
	}
}

func TestPolicyPatterns(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	layer, err := BuildProfile("policy", Document{
		Version:        1,
		Capabilities:   []Capability{{Scope: "bash", Action: ActionDeny, Pattern: "*curl*"}},
		SensitivePaths: []string{"~/.aws/*", "*.pem", "/srv/keys/*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := New()
	e.SetPolicy(layer)
	if e.Evaluate("Bash", "curl https://example.com/x").Allowed {
		t.Error("*curl* doesn't match a command with a slash")
	}
	for file, allowed := range map[string]bool{
		"/home/dev/.aws/credentials": false,
		"/home/dev/app/tls/ca.pem":   false,
		"/srv/keys/one":              false,
		"/srv/keys":                  false,
		"/srv/keys.md":               true,
		"/home/dev/app/main.go":      true,
	} {
		if got := e.EvaluateFiles("/tmp/x", file); got.Allowed != allowed {
			t.Errorf("%s: allowed = %v (%s), want %v", file, got.Allowed, got.Reason, allowed)
		}
	}
}
