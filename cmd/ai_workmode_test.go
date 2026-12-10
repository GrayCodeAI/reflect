package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// aiRecordingTool is a fake tool that records whether the engine
// ever invoked it. Named Write/Edit it proves the work-mode
// execution restriction denies by tool policy before dispatch.
type aiRecordingTool struct {
	name  string
	calls int
}

func (t *aiRecordingTool) Name() string               { return t.name }
func (t *aiRecordingTool) Description() string        { return "fake " + t.name }
func (t *aiRecordingTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (t *aiRecordingTool) Execute(context.Context, json.RawMessage) (string, error) {
	t.calls++
	return "fake " + t.name + " executed", nil
}

func newAIWorkModeSession(t *testing.T, reg *tool.Registry) (*engine.Session, string) {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	project := t.TempDir()
	sess := engine.NewSession("test", "test", "system", reg)
	sess.Tools().SetWorkingDir(project)
	sess.PermSvc().SetAllowedDirs([]string{project})
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	return sess, project
}

func execAITool(sess *engine.Session, name string, args map[string]interface{}) (string, bool) {
	ch := make(chan engine.StreamEvent, 32)
	return sess.Tools().ExecuteRegistered(context.Background(), types.ToolCall{
		ID:        "call-" + name,
		Name:      name,
		Arguments: args,
	}, ch)
}

func TestDirectiveWorkModeMapping(t *testing.T) {
	if got := directiveWorkMode(AIDirective{Mode: "?"}); got != engine.WorkModeReview {
		t.Fatalf("AI? mode = %q, want review", got)
	}
	for _, mode := range []string{"!", ""} {
		if got := directiveWorkMode(AIDirective{Mode: mode}); got != "" {
			t.Fatalf("mode %q mapped to %q, want empty (no forced mode)", mode, got)
		}
	}
	// An empty forced mode is a no-op, including on a nil session.
	if err := applyPrintWorkMode(nil, ""); err != nil {
		t.Fatalf("applyPrintWorkMode(nil, \"\") = %v, want nil", err)
	}
}

func TestAIQuestionRunDeniedMutatingTools(t *testing.T) {
	writeFake := &aiRecordingTool{name: "Write"}
	editFake := &aiRecordingTool{name: "Edit"}
	readFake := &aiRecordingTool{name: "Read"}
	reg := tool.NewRegistry(writeFake, editFake, readFake, tool.BashTool{})
	sess, project := newAIWorkModeSession(t, reg)

	// Session configuration and prepareSession both land on Act;
	// the directive mode is applied after them in runPrintWithMode
	// and must win.
	if err := sess.SetWorkMode(engine.WorkModeAct); err != nil {
		t.Fatal(err)
	}
	if err := applyPrintWorkMode(sess, directiveWorkMode(AIDirective{Mode: "?"})); err != nil {
		t.Fatal(err)
	}
	if sess.WorkMode() != engine.WorkModeReview {
		t.Fatalf("work mode = %q, want review", sess.WorkMode())
	}
	if !sess.Tools().ReadOnlyBash() {
		t.Fatal("Review must enable read-only Bash")
	}

	target := filepath.Join(project, "out.txt")
	out, failed := execAITool(sess, "Write", map[string]interface{}{"file_path": target, "content": "x"})
	if !failed || !strings.Contains(out, "read-only") {
		t.Fatalf("AI? Write = (%q, failed=%v), want read-only denial", out, failed)
	}
	if writeFake.calls != 0 {
		t.Fatalf("fake Write invoked %d times under AI?, want 0", writeFake.calls)
	}
	out, failed = execAITool(sess, "Edit", map[string]interface{}{"file_path": target, "old_string": "a", "new_string": "b"})
	if !failed || !strings.Contains(out, "read-only") {
		t.Fatalf("AI? Edit = (%q, failed=%v), want read-only denial", out, failed)
	}
	if editFake.calls != 0 {
		t.Fatalf("fake Edit invoked %d times under AI?, want 0", editFake.calls)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("AI? wrote %s (stat err = %v)", target, err)
	}

	// Bash stays visible in Review but only as a read-only
	// allowlist: a mutating command is denied and creates nothing.
	out, failed = execAITool(sess, "Bash", map[string]interface{}{"command": "touch mutated.txt"})
	if !failed {
		t.Fatalf("AI? mutating Bash succeeded: %q", out)
	}
	if _, err := os.Stat(filepath.Join(project, "mutated.txt")); !os.IsNotExist(err) {
		t.Fatalf("AI? Bash created mutated.txt (stat err = %v)", err)
	}

	// Read tools the AI? answer needs still run.
	out, failed = execAITool(sess, "Read", map[string]interface{}{"file_path": target})
	if failed || readFake.calls != 1 {
		t.Fatalf("AI? Read = (%q, failed=%v, calls=%d), want executed once", out, failed, readFake.calls)
	}
}

func TestAIExclaimRunUnaffected(t *testing.T) {
	writeFake := &aiRecordingTool{name: "Write"}
	editFake := &aiRecordingTool{name: "Edit"}
	reg := tool.NewRegistry(writeFake, editFake, tool.BashTool{})
	sess, project := newAIWorkModeSession(t, reg)

	if err := sess.SetWorkMode(engine.WorkModeAct); err != nil {
		t.Fatal(err)
	}
	if err := applyPrintWorkMode(sess, directiveWorkMode(AIDirective{Mode: "!"})); err != nil {
		t.Fatal(err)
	}
	if sess.WorkMode() != engine.WorkModeAct {
		t.Fatalf("AI! work mode = %q, want act (unchanged)", sess.WorkMode())
	}
	if sess.Tools().ReadOnlyBash() {
		t.Fatal("AI! must not enable read-only Bash")
	}

	target := filepath.Join(project, "out.txt")
	if out, failed := execAITool(sess, "Write", map[string]interface{}{"file_path": target, "content": "x"}); failed {
		t.Fatalf("AI! Write denied: %q", out)
	}
	if out, failed := execAITool(sess, "Edit", map[string]interface{}{"file_path": target, "old_string": "a", "new_string": "b"}); failed {
		t.Fatalf("AI! Edit denied: %q", out)
	}
	if writeFake.calls != 1 || editFake.calls != 1 {
		t.Fatalf("AI! fake calls Write=%d Edit=%d, want 1/1", writeFake.calls, editFake.calls)
	}
	if out, failed := execAITool(sess, "Bash", map[string]interface{}{"command": "touch touched.txt"}); failed {
		t.Fatalf("AI! Bash denied: %q", out)
	}
	if _, err := os.Stat(filepath.Join(project, "touched.txt")); err != nil {
		t.Fatalf("AI! Bash did not create touched.txt: %v", err)
	}
}

func TestNormalPrintWorkModeUnaffected(t *testing.T) {
	writeFake := &aiRecordingTool{name: "Write"}
	reg := tool.NewRegistry(writeFake)
	sess, project := newAIWorkModeSession(t, reg)

	// runPrint (empty forced mode) on a default/Act session: Write runs.
	if err := applyPrintWorkMode(sess, ""); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(project, "out.txt")
	if out, failed := execAITool(sess, "Write", map[string]interface{}{"file_path": target, "content": "x"}); failed || writeFake.calls != 1 {
		t.Fatalf("normal print Write = (%q, failed=%v, calls=%d), want executed", out, failed, writeFake.calls)
	}

	// Nor does an empty forced mode clobber a resumed session's
	// saved mode (prepareSession semantics for non-watch runs).
	if err := sess.SetWorkMode(engine.WorkModeReview); err != nil {
		t.Fatal(err)
	}
	if err := applyPrintWorkMode(sess, ""); err != nil {
		t.Fatal(err)
	}
	if sess.WorkMode() != engine.WorkModeReview {
		t.Fatalf("empty mode changed resumed mode to %q, want review preserved", sess.WorkMode())
	}
}
