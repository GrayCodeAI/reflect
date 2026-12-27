package cmd

import (
	"reflect"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"

	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestMissionFeaturesFromTasks(t *testing.T) {
	store := &tool.TaskStore{}
	store.Reset()
	root := store.Create("Root", "Root behavior", "", nil)
	child := store.Create("Child", "Child behavior", "", nil)
	store.Update(child.ID, func(task *tool.Task) {
		task.Dependencies = []tool.TaskDependency{{TargetID: root.ID, Type: "blocks"}}
	})

	features, waves, err := missionFeaturesFromTasks(store, "mission123")
	if err != nil {
		t.Fatalf("missionFeaturesFromTasks() error = %v", err)
	}
	if len(features) != 2 {
		t.Fatalf("features = %d, want 2", len(features))
	}
	if len(waves) != 2 || len(waves[0]) != 1 || waves[0][0] != root.ID || waves[1][0] != child.ID {
		t.Fatalf("waves = %#v", waves)
	}
	if features[0].Branch != "reflect-mission/mission123/"+root.ID {
		t.Fatalf("branch = %q", features[0].Branch)
	}
	if features[0].Status != mission.FeaturePending {
		t.Fatalf("status = %s, want pending", features[0].Status)
	}
}

// Tasks carrying declared_paths (metadata) become feature DeclaredPaths so
// the mission pre-claim reserves them; tasks without any keep nil (no-op).
func TestMissionFeaturesFromTasksDeclaredPaths(t *testing.T) {
	store := &tool.TaskStore{}
	store.Reset()
	root := store.Create("Root", "Root behavior", "", map[string]any{
		tool.DeclaredPathsMetadataKey: []any{"internal/api/*.go"},
	})
	child := store.Create("Child", "Child behavior", "", nil)
	store.Update(child.ID, func(task *tool.Task) {
		task.Dependencies = []tool.TaskDependency{{TargetID: root.ID, Type: "blocks"}}
	})

	features, _, err := missionFeaturesFromTasks(store, "mission123")
	if err != nil {
		t.Fatalf("missionFeaturesFromTasks() error = %v", err)
	}
	if len(features) != 2 {
		t.Fatalf("features = %d, want 2", len(features))
	}
	if !reflect.DeepEqual(features[0].DeclaredPaths, []string{"internal/api/*.go"}) {
		t.Fatalf("root DeclaredPaths = %v, want [internal/api/*.go]", features[0].DeclaredPaths)
	}
	if features[1].DeclaredPaths != nil {
		t.Fatalf("child DeclaredPaths = %v, want nil (legacy no-pre-claim)", features[1].DeclaredPaths)
	}
}

func TestMissionTaskSessionRequiresSameLocalDirectoryAndIsPrivate(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	root := t.TempDir()
	log := eventlog.New(nil)
	board, err := tool.SessionTaskBoard(log)
	if err != nil {
		t.Fatal(err)
	}
	task := board.Create("Review changes", "Check each file", "", nil)
	events, err := eventlog.MarshalWire(log.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	const id = "saved-board"
	if err := session.Save(&session.Session{ID: id, CWD: root, Events: events}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct{ cwd, id string }{{t.TempDir(), id}, {root, "../saved-board"}} {
		if _, err := missionTaskBoard(bad.cwd, bad.id); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	for i := 0; i < 2; i++ {
		snapshot, err := missionTaskBoard(root, id)
		if err != nil {
			t.Fatal(err)
		}
		tasks := snapshot.List()
		if len(tasks) != 1 || tasks[0].ID != task.ID || tasks[0].Subject != task.Subject {
			t.Fatalf("board changed: %+v", tasks)
		}
		snapshot.Delete(task.ID)
	}
}
