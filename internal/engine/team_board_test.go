package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestSharedTasksThroughNestedToolsAreDurableAndSessionOwned(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	registry := tool.NewRegistry(tool.TaskCreateTool{}, tool.TaskListTool{}, tool.TaskUpdateTool{}, tool.TaskGetTool{})
	makeRoot := func() *Session {
		s := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "system", registry, false)
		s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		return s
	}
	root, other := makeRoot(), makeRoot()
	child := root.SubSession("diagnostic", "child", nil)
	nested := child.SubSession("diagnostic", "grandchild", nil)
	nested.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	execute := func(s *Session, name string, args map[string]any) string {
		t.Helper()
		out, failed := s.Tools().ExecuteRegistered(t.Context(), types.ToolCall{ID: "fixture", Name: name, Arguments: args}, nil)
		if failed {
			t.Fatalf("%s: %s", name, out)
		}
		return out
	}
	execute(nested, "TaskCreate", map[string]any{"subject": "Review changes", "description": "Read the diff"})
	execute(root, "TaskUpdate", map[string]any{"taskId": "task_1", "owner": "reviewer", "status": "reviewing"})
	if got := execute(other, "TaskList", map[string]any{}); strings.Contains(got, "Review changes") {
		t.Fatalf("other root saw task: %s", got)
	}
	board, err := child.SessionTasks()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := range 12 {
		wg.Go(func() { board.Create(fmt.Sprintf("parallel %d", n), "task", "", nil) })
	}
	wg.Wait()
	original := execute(root, "TaskGet", map[string]any{"taskId": "task_1"})
	if !strings.Contains(original, "reviewer") || !strings.Contains(original, "reviewing") {
		t.Fatalf("missing assignment: %s", original)
	}
	resumed := makeRoot()
	if err := resumed.RestoreConversation(root.RawMessages(), root.JournalWire()); err != nil {
		t.Fatal(err)
	}
	got := execute(resumed, "TaskGet", map[string]any{"taskId": "task_1"})
	if got != original {
		t.Fatalf("resumed task %s want %s", got, original)
	}
	var list struct{ Tasks []json.RawMessage }
	if err := json.Unmarshal([]byte(execute(resumed, "TaskList", map[string]any{})), &list); err != nil || len(list.Tasks) != 13 {
		t.Fatalf("resumed count %d err %v", len(list.Tasks), err)
	}
	if got := execute(resumed, "TaskCreate", map[string]any{"subject": "new", "description": "after restart"}); !strings.Contains(got, "task_14") {
		t.Fatalf("resumed task ID: %s", got)
	}
}
