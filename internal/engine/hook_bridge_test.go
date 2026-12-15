package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/tool"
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
