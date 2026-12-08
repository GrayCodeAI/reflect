// predict.go predicts which files in a project are most
// likely to be relevant to the next edit, given the user's prompt, recent
// edits (a RecentEditTracker), the import graph, and a symbol map. The
// output is consumed by the change-set-aware context builder to populate
// a small, focused working set.
package repomap

import (
	"time"
)

// RelevancePrediction holds predicted files with their relevance scores.
type RelevancePrediction struct {
	Files []PredictedFile
}

// PredictedFile is a file predicted to be relevant to the current task.
type PredictedFile struct {
	Path   string
	Score  float64
	Reason string // why it was predicted relevant
}

// RecentEdit tracks a file that was recently modified.
type RecentEdit struct {
	Path string
	At   time.Time
}
