package spec

import "testing"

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
