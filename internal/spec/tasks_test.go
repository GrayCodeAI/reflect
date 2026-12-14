package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAnalyzeTaskGroupsDefaultsIndependentTasksToParallel(t *testing.T) {
	groups := AnalyzeTaskGroups([]Task{
		{ID: "1", Description: "a", Files: []string{"a.go"}},
		{ID: "2", Description: "b", Files: []string{"b.go"}},
	})
	if len(groups) != 1 {
		t.Fatalf("got %d groups, want 1", len(groups))
	}
	if !groups[0].Parallel || len(groups[0].Tasks) != 2 {
		t.Fatalf("independent tasks should form one parallel group: %+v", groups[0])
	}
}

func TestAnalyzeTaskGroupsSerializesSharedFiles(t *testing.T) {
	groups := AnalyzeTaskGroups([]Task{
		{ID: "1", Description: "a", Files: []string{"shared.go"}},
		{ID: "2", Description: "b", Files: []string{"shared.go"}},
	})
	if len(groups) != 1 || groups[0].Parallel {
		t.Fatalf("shared files should force a sequential group: %+v", groups)
	}
	if len(groups[0].Tasks) != 2 {
		t.Fatalf("expected both tasks in the sequential group: %+v", groups[0])
	}
}

func TestAnalyzeTaskGroupsSerializesDependencies(t *testing.T) {
	groups := AnalyzeTaskGroups([]Task{
		{ID: "1", Description: "a"},
		{ID: "2", Description: "b", DependsOn: []string{"1"}},
	})
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(groups))
	}
	if !groups[0].Parallel || len(groups[0].Tasks) != 1 {
		t.Fatalf("independent task should be parallel: %+v", groups[0])
	}
	if groups[1].Parallel || len(groups[1].Tasks) != 1 {
		t.Fatalf("dependent task should be sequential: %+v", groups[1])
	}
}

func TestMarkTaskCompletedAndLatestSpecWithTasks(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, ".reflect", "specs", "old-done")
	newDir := filepath.Join(root, ".reflect", "specs", "active-feature")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "tasks.md"), []byte("# Tasks\n- [x] finished item\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make old-done newer mtime to verify unchecked tasks are still preferred.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(oldDir, "tasks.md"), future, future); err != nil {
		t.Fatal(err)
	}

	tasksPath := filepath.Join(newDir, "tasks.md")
	initial := "# Tasks\n\n## Phase 1\n- [ ] build lexer [P]\n- [ ] build parser\n"
	if err := os.WriteFile(tasksPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	slug, err := LatestSpecWithTasks(root)
	if err != nil {
		t.Fatalf("LatestSpecWithTasks: %v", err)
	}
	if slug != "active-feature" {
		t.Fatalf("LatestSpecWithTasks = %q, want active-feature", slug)
	}

	parsed := ParseTasks(initial)
	if len(parsed) != 2 {
		t.Fatalf("ParseTasks got %d tasks, want 2", len(parsed))
	}
	if err := MarkTaskCompleted(tasksPath, parsed[0]); err != nil {
		t.Fatalf("MarkTaskCompleted: %v", err)
	}
	after, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "- [x] build lexer") {
		t.Fatalf("expected first task marked complete, got:\n%s", after)
	}
	if !strings.Contains(string(after), "- [ ] build parser") {
		t.Fatalf("expected second task still unchecked, got:\n%s", after)
	}
}
