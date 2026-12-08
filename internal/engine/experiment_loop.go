package engine

import (
	"time"
)

// ExperimentResult holds the outcome of a single autonomous experiment.
type ExperimentResult struct {
	ID       int
	Change   string // description of what was tried
	Passed   bool
	Metric   string // validation output
	Duration time.Duration
	Kept     bool
}

// ExperimentLoop runs autonomous iterations: modify → validate → keep/discard.
type ExperimentLoop struct {
	WorkDir     string
	MaxIters    int
	Timeout     time.Duration // per-iteration timeout
	ValidateCmd string        // command to validate (e.g. "go test ./...")
	Results     []ExperimentResult
}
