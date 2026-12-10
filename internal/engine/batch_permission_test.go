package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// TestBatchHonorsDenyRules guards against the regression where Batch executed
// read-only inner calls directly and bypassed the session's personal ceiling
// (never-allow) and disallowed-tools rules.
func TestBatchHonorsDenyRules(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := tool.NewRegistry(tool.FileReadTool{}, tool.BatchTool{})
	s := NewSession("", "", "test", registry)
	s.PermSvc().SetAllowedDirs([]string{dir})
	// YOLO is the allow-all mode post-collapse (former Full is now
	// Semi-auto); the deny rules below must still win over it.
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	s.PermSvc().SetNeverAllow([]string{"Read"})
	s.PermSvc().ReplaceSessionRules(nil, []string{"Read"})
	s.Tools().SetWorkingDir(dir)

	ch := make(chan StreamEvent, 64)
	go func() {
		for range ch {
		}
	}()
	defer close(ch)

	direct := s.executeSingleTool(context.Background(), types.ToolCall{
		ID:        "1",
		Name:      "Read",
		Arguments: map[string]interface{}{"path": secret},
	}, ch, 1, "")
	if !direct.isErr {
		t.Fatalf("direct Read should be denied, got output %q", direct.output)
	}

	batched := s.executeSingleTool(context.Background(), types.ToolCall{
		ID:   "2",
		Name: "Batch",
		Arguments: map[string]interface{}{
			"calls": []interface{}{map[string]interface{}{
				"tool":  "Read",
				"input": map[string]interface{}{"path": secret},
			}},
		},
	}, ch, 1, "")
	if !batched.isErr {
		t.Fatalf("Batch{Read} must not bypass deny rules, got output %q", batched.output)
	}
	if !strings.Contains(batched.output, "denied") && !strings.Contains(batched.output, "permission") {
		t.Fatalf("expected permission denial, got %q", batched.output)
	}
	if strings.Contains(batched.output, "TOP-SECRET-CONTENT") {
		t.Fatal("Batch leaked denied file contents")
	}
}
