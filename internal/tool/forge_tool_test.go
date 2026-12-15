package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/forge"
)

func TestForgeTool_BindStatusAndSetState(t *testing.T) {
	var lastAction string
	runner := func(_ context.Context, _ string, bin string, args ...string) ([]byte, error) {
		if bin == "git" {
			return []byte("git@github.com:GrayCodeAI/reflect.git\n"), nil
		}
		if bin == "gh" && len(args) >= 2 && args[1] == "ready" {
			lastAction = "ready"
			return []byte("ok"), nil
		}
		return []byte(`{"number":17,"title":"Fix X","url":"https://github.com/GrayCodeAI/reflect/pull/17","state":"OPEN","baseRefName":"main","headRefName":"fix/x","mergeable":"MERGEABLE","reviewDecision":"NONE"}`), nil
	}
	tr := forge.NewSessionTracker(runner)
	ctx := WithToolContext(context.Background(), &ToolContext{
		WorkingDir: t.TempDir(),
		Forge:      func() *forge.SessionTracker { return tr },
	})

	bindIn, _ := json.Marshal(map[string]any{"action": "bind", "number": 17})
	out, err := (ForgeTool{}).Execute(ctx, bindIn)
	if err != nil || !strings.Contains(out, `"number": 17`) {
		t.Fatalf("Forge bind failed: err=%v out=%q", err, out)
	}

	readyIn, _ := json.Marshal(map[string]any{"action": "ready"})
	out, err = (ForgeTool{}).Execute(ctx, readyIn)
	if err != nil || lastAction != "ready" || !strings.Contains(out, "#17") {
		t.Fatalf("Forge ready failed: err=%v out=%q last=%q", err, out, lastAction)
	}
}
