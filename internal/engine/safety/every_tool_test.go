package safety

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/governance"
)

// yoloIn returns an engine that asks nothing and a function that decides about
// calls in a new workspace with the file src/a.go, a link to it and a link into
// the Git directory.
func yoloIn(t *testing.T) (*PermissionEngine, string, func(name string, args map[string]any) Decision) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"src", ".git/hooks", "keys"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"hooks": ".git/hooks", "notes": "keys/one"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skip(err)
		}
	}
	pe := NewPermissionEngine()
	pe.Governance = governance.New()
	pe.Autonomy = AutonomyYOLO
	return pe, dir, func(name string, args map[string]any) Decision {
		return pe.EvaluateTool(context.Background(), ToolCallInfo{Name: name, Args: args, WorkingDir: dir})
	}
}

// A rule against a command is about the command, not about the tool that would
// run it. At yolo nothing else stops these calls.
func TestBashRulesHoldForEveryShell(t *testing.T) {
	pe, _, decide := yoloIn(t)
	pushes := map[string]map[string]any{
		"Bash":           {"command": "cd app && git push origin main"},
		"PowerShell":     {"command": "git push origin main"},
		"Jobs":           {"action": "run", "command": "git push origin main"},
		"Monitor":        {"command": "git push --porcelain"},
		"TerminalCreate": {"command": "git push"},
		"TerminalSend":   {"terminal_id": "1", "input": "git push origin main"},
		"Git":            {"subcommand": "push", "args": []any{"origin", "main"}},
	}
	others := map[string]map[string]any{
		"Jobs":           {"action": "read", "id": "bash-1"},
		"Monitor":        {"command": "tail -f log"},
		"TerminalCreate": {},
		"TerminalSend":   {"terminal_id": "1", "input": "ls"},
		"Git":            {"subcommand": "commit", "args": []any{"-m", "say how to git push; git push origin main"}},
	}
	check := func(rule string) {
		t.Helper()
		for name, args := range pushes {
			if d := decide(name, args); d.Outcome != DecisionDeny {
				t.Errorf("%s: %s %v = %s (%s), want deny", rule, name, args, d.Outcome, d.Reason)
			}
		}
		for name, args := range others {
			if d := decide(name, args); d.Outcome != DecisionAllow {
				t.Errorf("%s: %s %v = %s (%s), want allow", rule, name, args, d.Outcome, d.Reason)
			}
		}
	}
	pe.SetNeverAllow([]string{"Bash(git push *)"})
	check("never")
	pe.SetNeverAllow(nil)
	pe.Memory.DenySpec("Bash(git push *)")
	check("deny")

	// Without a pattern the rule is for every command.
	pe, _, decide = yoloIn(t)
	pe.SetNeverAllow([]string{"Bash"})
	for _, name := range []string{"Jobs", "Monitor", "TerminalCreate", "TerminalSend", "Git"} {
		args := map[string]any{"action": "run", "command": "ls", "input": "ls", "subcommand": "status"}
		if d := decide(name, args); d.Outcome != DecisionDeny {
			t.Errorf("never Bash: %s = %s, want deny", name, d.Outcome)
		}
	}
	// An allow rule stays with its tool.
	pe, _, decide = yoloIn(t)
	pe.Autonomy = AutonomySemiAuto
	pe.Memory.AlwaysAllow("Bash(make *)")
	if d := decide("Jobs", map[string]any{"action": "run", "command": "make all"}); d.Outcome != DecisionAsk {
		t.Errorf("allow Bash(make *): Jobs = %s, want ask", d.Outcome)
	}
}

// Who protects a file from Write or Edit does not know about the other tools
// that change files.
func TestFileRulesHoldForEveryEditor(t *testing.T) {
	changes := map[string]map[string]any{
		"Write":           {"path": "go.lock", "content": "x"},
		"Edit":            {"path": "go.lock", "old_str": "a", "new_str": "b"},
		"MultiEdit":       {"path": "go.lock"},
		"NotebookEdit":    {"path": "go.lock"},
		"Patch":           {"patch": "*** Begin Patch\n*** Update File: src/a.go\n@@@ a @@@\n*** Delete File: go.lock\n*** End Patch"},
		"AtomicMultiEdit": {"operations": []any{map[string]any{"type": "modify", "path": "src/a.go"}, map[string]any{"type": "delete", "path": "go.lock"}}},
	}
	for _, rule := range []string{"Write(*.lock)", "Edit(go.lock)"} {
		pe, _, decide := yoloIn(t)
		pe.SetNeverAllow([]string{rule})
		denied := func(kind string) {
			t.Helper()
			for name, args := range changes {
				if d := decide(name, args); d.Outcome != DecisionDeny {
					t.Errorf("%s %s: %s = %s (%s), want deny", kind, rule, name, d.Outcome, d.Reason)
				}
			}
			for name, args := range map[string]map[string]any{"Read": {"path": "go.lock"}, "Write": {"path": "src/a.go"}} {
				if d := decide(name, args); d.Outcome != DecisionAllow {
					t.Errorf("%s %s: %s %v = %s (%s), want allow", kind, rule, name, args, d.Outcome, d.Reason)
				}
			}
		}
		denied("never")
		pe.SetNeverAllow(nil)
		pe.Memory.DenySpec(rule)
		denied("deny")
	}
	// Not to rewrite whole files is a rule about the tool, not about files.
	pe, _, decide := yoloIn(t)
	pe.SetNeverAllow([]string{"Write"})
	if d := decide("Edit", changes["Edit"]); d.Outcome != DecisionAllow {
		t.Errorf("never Write: Edit = %s (%s), want allow", d.Outcome, d.Reason)
	}
}

// Semi-auto writes only where the user would see it: not through a link into
// the Git directory, whose hooks run on the next commit. And the workspace is
// that of the session, not the directory in which Reflect was started.
func TestSemiAutoWritesOnlyInTheWorkspace(t *testing.T) {
	pe, dir, decide := yoloIn(t)
	pe.Autonomy = AutonomySemiAuto
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]DecisionOutcome{
		"src/b.go":                        DecisionAllow,
		filepath.Join(dir, "src", "b.go"): DecisionAllow,
		"hooks/pre-commit":                DecisionAsk,
		".git/config":                     DecisionAsk,
		"elsewhere/a.go":                  DecisionAsk,
		"../a.go":                         DecisionAsk,
		filepath.Join(outside, "a.go"):    DecisionAsk,
		"src/.env.local":                  DecisionAsk,
	} {
		if d := decide("Write", map[string]any{"path": file}); d.Outcome != want {
			t.Errorf("Write %s = %s (%s), want %s", file, d.Outcome, d.Reason, want)
		}
	}
}

// Patterns of a policy know a call by its command, its file, or the name of its
// tool, and files by the name that leads to them in the end.
func TestPolicyDecidesAboutCalls(t *testing.T) {
	pe, dir, decide := yoloIn(t)
	set := func(failClosed bool, sensitive []string, rows ...governance.Capability) {
		t.Helper()
		layer, err := governance.BuildProfile("policy", governance.Document{Version: 1, FailClosed: failClosed, Capabilities: rows, SensitivePaths: sensitive})
		if err != nil {
			t.Fatal(err)
		}
		pe.Governance.SetPolicy(layer)
	}
	deny := func(scope governance.ScopeName, pattern string) governance.Capability {
		return governance.Capability{Scope: scope, Action: governance.ActionDeny, Pattern: pattern}
	}
	allow := func(scope governance.ScopeName, pattern string) governance.Capability {
		return governance.Capability{Scope: scope, Action: governance.ActionAllow, Pattern: pattern}
	}
	type call struct {
		tool string
		args map[string]any
		want DecisionOutcome
	}
	check := func(what string, calls ...call) {
		t.Helper()
		for _, c := range calls {
			if d := decide(c.tool, c.args); d.Outcome != c.want {
				t.Errorf("%s: %s %v = %s (%s), want %s", what, c.tool, c.args, d.Outcome, d.Reason, c.want)
			}
		}
	}
	fetch := func(url string) map[string]any {
		return map[string]any{"url": url, "prompt": "https://docs.example.com/"}
	}

	set(false, nil, deny("network", "WebFetch"), deny("mcp", ""), deny("filesystem_write", ""))
	check(
		"deny by name",
		call{"WebFetch", fetch("https://example.com"), DecisionDeny},
		call{"WebSearch", map[string]any{"query": "x"}, DecisionAllow},
		call{"mcp__linear__create_issue", map[string]any{"title": "x"}, DecisionDeny},
		call{"NotebookEdit", map[string]any{"path": "a.ipynb"}, DecisionDeny},
		call{"Patch", map[string]any{"patch": ""}, DecisionDeny},
	)
	set(true, nil, allow("filesystem_read", "Read"), allow("network", "https://docs.example.com/*"), allow("filesystem_write", "src/*"), allow("bash", "git status*"))
	check(
		"allow list",
		call{"Read", map[string]any{"path": "main.go"}, DecisionAllow},
		call{"Grep", map[string]any{"pattern": "x"}, DecisionDeny},
		call{"WebFetch", fetch("https://docs.example.com/a"), DecisionAllow},
		call{"WebFetch", fetch("https://example.com/a"), DecisionDeny},
		call{"Write", map[string]any{"path": "src/b.go"}, DecisionAllow},
		call{"Write", map[string]any{"path": filepath.Join(dir, "src", "b.go")}, DecisionAllow},
		call{"Write", map[string]any{"path": "notes"}, DecisionDeny},
		call{"Jobs", map[string]any{"action": "run", "command": "git status"}, DecisionAllow},
		call{"Jobs", map[string]any{"action": "run", "command": "git status; make"}, DecisionDeny},
		call{"Git", map[string]any{"subcommand": "push"}, DecisionDeny},
	)
	set(false, []string{"keys/*", "/srv/certs/*"})
	check(
		"sensitive paths",
		call{"Read", map[string]any{"path": "keys/one"}, DecisionDeny},
		call{"Read", map[string]any{"path": "notes"}, DecisionDeny}, // a link to keys/one
		call{"Read", map[string]any{"path": "src/a.go"}, DecisionAllow},
		call{"Grep", map[string]any{"pattern": "BEGIN", "path": "keys"}, DecisionDeny},
		call{"Bash", map[string]any{"command": "cat keys/one"}, DecisionDeny},
		call{"Bash", map[string]any{"command": "cd keys && cat one"}, DecisionDeny},
		call{"Bash", map[string]any{"command": "cat notes"}, DecisionDeny},
		call{"Bash", map[string]any{"command": "cd /srv && cp certs/ca.pem /tmp"}, DecisionDeny},
		call{"Monitor", map[string]any{"command": "tail -f /srv/certs/log"}, DecisionDeny},
		call{"Bash", map[string]any{"command": "echo keys and notes in general"}, DecisionDeny}, // both exist here
		call{"Bash", map[string]any{"command": "git commit -m 'monkeys/one'"}, DecisionAllow},
		call{"Edit", map[string]any{"path": "src/a.go", "old_str": "keys/one", "new_str": "keys/two"}, DecisionAllow},
		call{"AtomicMultiEdit", map[string]any{"operations": []any{map[string]any{"type": "rename", "old_path": "keys/one", "path": "x"}}}, DecisionDeny},
	)
}

// Each tool belongs to the scopes of a policy that its effects ask for.
func TestScopesCoverEveryTool(t *testing.T) {
	scopes := map[Capability]governance.ScopeName{
		CapabilityFilesystemWrite:   "filesystem_write",
		CapabilityFilesystemDelete:  "filesystem_delete",
		CapabilityNetworkAccess:     "network",
		CapabilityCredentialsAccess: "secrets",
		CapabilitySpecRead:          "spec",
		CapabilitySpecWrite:         "spec",
		CapabilitySpecApprove:       "spec",
	}
	exceptions := map[string]string{
		"filesystem_write Memory":      "keeps its own notes",
		"filesystem_delete Memory":     "keeps its own notes",
		"filesystem_write TodoWrite":   "keeps the list of the session",
		"filesystem_write TaskCreate":  "keeps the list of the session",
		"filesystem_write TaskUpdate":  "keeps the list of the session",
		"filesystem_write Batch":       "only calls tools that read",
		"network RemoteRead":           "the connection is Reflect's own",
		"network RemoteList":           "the connection is Reflect's own",
		"network RemoteWrite":          "the connection is Reflect's own",
		"network RemoteRun":            "the connection is Reflect's own",
		"network MCPLSP":               "starts a language server on this machine",
		"network ListMcpResourcesTool": "belongs to the scope mcp",
		"network ReadMcpResourceTool":  "belongs to the scope mcp",
		"network McpAuth":              "belongs to the scope mcp",
	}
	for name, policy := range toolPolicies {
		covered := governance.ScopesForTool(name)
		for _, capability := range policy.Capabilities {
			scope, ok := scopes[capability]
			if !ok || slices.Contains(covered, scope) || exceptions[string(scope)+" "+name] != "" {
				continue
			}
			t.Errorf("%s has %s but isn't in the scope %s", name, capability, scope)
		}
		if _, shell := shellLine(ToolCallInfo{Name: name, Args: map[string]any{"action": "run"}}); shell && !slices.Contains(covered, "bash") {
			t.Errorf("%s runs commands but isn't in the scope bash", name)
		}
	}
	for scope, list := range governance.ScopeCatalog {
		for _, name := range strings.Split(list, ",") {
			if !isKnownTool(name) && !slices.Contains([]string{"MCPTool", "CoreMemoryRead", "CoreMemorySearch"}, name) {
				t.Errorf("the scope %s names %s, which is no tool", scope, name)
			}
		}
	}
}
