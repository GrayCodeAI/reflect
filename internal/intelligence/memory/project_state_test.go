package memory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestProjectMetricsStayOutsideCheckout(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	project := t.TempDir()
	tracker := NewContinuityTracker(project)
	tracker.StartSession("session-one", true)
	tracker.EndSession(true)
	tracker.Save()
	metrics := NewRetrievalMetrics(project)
	metrics.RecordRecall("private query", 1, 12, "read")
	metrics.Save()

	if files, err := os.ReadDir(project); err != nil || len(files) != 0 {
		t.Fatalf("metrics changed the checkout: %v (%v)", files, err)
	}
	for _, file := range []string{"continuity.json", "retrieval_metrics.json"} {
		if _, err := os.Stat(filepath.Join(storage.ProjectStateDir(project), file)); err != nil {
			t.Fatal(err)
		}
	}
	if got := NewRetrievalMetrics(project).TotalRecalls(); got != 1 {
		t.Fatalf("reload lost recorded queries: got %d, want 1", got)
	}
	if got := NewRetrievalMetrics(t.TempDir()).TotalRecalls(); got != 0 {
		t.Fatalf("another project inherited %d queries", got)
	}
}
