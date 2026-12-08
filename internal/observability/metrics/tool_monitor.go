package metrics

import (
	"time"
)

// ToolExecution records a single tool invocation.
type ToolExecution struct {
	Name      string
	StartTime time.Time
	Duration  time.Duration
	Success   bool
	Error     string
}

// ToolStats holds aggregated tool metrics.
type ToolStats struct {
	TotalCalls    int
	SuccessCalls  int
	FailedCalls   int
	ActiveCalls   int
	TotalDuration time.Duration
	PerTool       map[string]*ToolMetrics
}

// ToolMetrics holds per-tool metrics.
type ToolMetrics struct {
	Name          string
	Calls         int
	Failures      int
	TotalDuration time.Duration
}
