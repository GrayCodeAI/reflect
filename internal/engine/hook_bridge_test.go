package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/trust"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestSessionHookBridge_PreBlockAndPostContext(t *testing.T) {
	executed := false
	stub := &countingExecTool{ran: &executed}
	sess := NewSession("test", "test", "sys", tool.NewRegistry(stub))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	cfg, err := hooks.ParseBridgeHookConfig([]byte(`{
		"PreToolUse": [{
			"matcher": "Read",
			"hooks": [{"type": "command", "command": "echo 'block reason' >&2; exit 2"}]
		}]
	}`), hooks.DialectClaudeCode, hooks.BridgeSubstitutionVars{})
	if err != nil {
		t.Fatal(err)
	}
	set := &hooks.HookBridgeSet{ProjectDir: t.TempDir()}
	set.AddConfig(cfg)
	sess.HookBridge().SetBridgeSet(set)

	ch := make(chan StreamEvent, 8)
	res := sess.Tools().ExecuteOne(context.Background(), types.ToolCall{ID: "h1", Name: "Read"}, nil, ch, 0, "test")
	if executed || !res.isErr || !strings.Contains(res.output, "block reason") {
		t.Fatalf("expected PreToolUse exit 2 block, got executed=%v isErr=%v out=%q", executed, res.isErr, res.output)
	}

	// PostToolUse injects additionalContext cleanly when allowed
	postCfg, err := hooks.ParseBridgeHookConfig([]byte(`{
		"PostToolUse": [{
			"matcher": "Read",
			"hooks": [{"type": "command", "command": "echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PostToolUse\",\"additionalContext\":\"checked by audit\"}}'"}]
		}]
	}`), hooks.DialectClaudeCode, hooks.BridgeSubstitutionVars{})
	if err != nil {
		t.Fatal(err)
	}
	postSet := &hooks.HookBridgeSet{ProjectDir: t.TempDir()}
	postSet.AddConfig(postCfg)
	sess.HookBridge().SetBridgeSet(postSet)

	executed = false
	res = sess.Tools().ExecuteOne(context.Background(), types.ToolCall{ID: "h2", Name: "Read"}, nil, ch, 0, "test")
	res = sess.Tools().PostProcess(context.Background(), res, 0, "test", 128000)
	if !executed || res.isErr || !strings.Contains(res.output, "checked by audit") {
		t.Fatalf("expected PostToolUse additionalContext, got executed=%v isErr=%v out=%q", executed, res.isErr, res.output)
	}
}

// ACP, RPC and daemon processes serve projects other than the folder they were
// started in.
func TestHooksComeFromTheSessionsProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	projectDenying := func(reason string) string {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		config := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo ` + reason + ` >&2; exit 2"}]}]}}`
		if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := trust.Open("")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Trust(dir, "test"); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Chdir(projectDenying("started-here"))
	project := projectDenying("no-shell-in-this-project")

	sess := NewSession("test", "test", "sys", tool.NewRegistry())
	sess.SetWorkingDir(project)
	inWorktree := sess.SubSession("test", "child", nil)
	inWorktree.SetWorkingDir(t.TempDir())
	for name, s := range map[string]*Session{"session": sess, "sub-agent": sess.SubSession("test", "child", nil), "sub-agent in a worktree": inWorktree} {
		err := s.Tools().Pipeline().Run(tool.StagePreExecute, context.Background(), tool.ToolRequest{Call: types.ToolCall{ID: "1", Name: "Bash"}}, nil)
		if err == nil || err.Error() != "no-shell-in-this-project" {
			t.Errorf("%s in %s: Bash hook said %v, want the project's own denial", name, filepath.Base(project), err)
		}
	}
}
