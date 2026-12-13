package tool

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// DeclaredPaths parsing: the task format has no dedicated file/path field,
// so paths ride in Metadata (declared_paths / declaredPaths). Persisted
// tasks reload metadata as []any; in-memory tasks may carry []string.
func TestTaskDeclaredPathsShapes(t *testing.T) {
	cases := []struct {
		name string
		task *Task
		want []string
	}{
		{"none", &Task{}, nil},
		{"nil metadata", &Task{Metadata: nil}, nil},
		{
			"string list", &Task{Metadata: map[string]any{"declared_paths": []string{"internal/api/*.go", "internal/api/handler.go"}}},
			[]string{"internal/api/*.go", "internal/api/handler.go"},
		},
		{
			"any list (persisted)", &Task{Metadata: map[string]any{"declared_paths": []any{"a/b.go", "c/*.go"}}},
			[]string{"a/b.go", "c/*.go"},
		},
		{
			"camel alias", &Task{Metadata: map[string]any{"declaredPaths": []any{"x.go"}}},
			[]string{"x.go"},
		},
		{
			"single string", &Task{Metadata: map[string]any{"declared_paths": "solo.go"}},
			[]string{"solo.go"},
		},
		{"trim dedup both keys", &Task{Metadata: map[string]any{
			"declared_paths":  []any{" a.go ", "", "a.go"},
			"declaredPaths":   []string{"b.go", "a.go"},
			"unrelated":       "ignored.go",
			"declared_paths2": []string{"nope.go"},
		}}, []string{"a.go", "b.go"}},
		{
			"non-string elems dropped", &Task{Metadata: map[string]any{"declared_paths": []any{42, "ok.go", nil}}},
			[]string{"ok.go"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.task.DeclaredPaths(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DeclaredPaths() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTaskCreateDeclaredPathsStoredAndExposed(t *testing.T) {
	globalTaskStore.Reset()

	input, _ := json.Marshal(map[string]any{
		"subject":        "API handlers",
		"description":    "Implement handlers",
		"declared_paths": []string{"internal/api/*.go"},
		"metadata":       map[string]any{"declared_paths": []any{"internal/api/handler.go", "internal/api/*.go"}},
	})
	result, err := (TaskCreateTool{}).Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("TaskCreate: %v", err)
	}
	var created struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(result), &created); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	stored, ok := globalTaskStore.Get(created.Task.ID)
	if !ok {
		t.Fatal("created task not in store")
	}
	want := []string{"internal/api/handler.go", "internal/api/*.go"}
	if got := stored.DeclaredPaths(); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored DeclaredPaths() = %v, want merged %v", got, want)
	}

	getInput, _ := json.Marshal(map[string]string{"taskId": created.Task.ID})
	getOut, err := (TaskGetTool{}).Execute(context.Background(), getInput)
	if err != nil {
		t.Fatalf("TaskGet: %v", err)
	}
	var got struct {
		Task struct {
			DeclaredPaths []string `json:"declared_paths"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(getOut), &got); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if !reflect.DeepEqual(got.Task.DeclaredPaths, want) {
		t.Fatalf("TaskGet declared_paths = %v, want %v", got.Task.DeclaredPaths, want)
	}
}
