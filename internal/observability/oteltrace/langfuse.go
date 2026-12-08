// Package trace provides Langfuse tracing integration for LLM observability.
package oteltrace

import (
	contracts "github.com/GrayCodeAI/reflect/internal/contracts/events"
)

// TraceEvent represents a single LLM call trace.
type TraceEvent = contracts.TraceEvent

// UsageInfo tracks token usage.
type UsageInfo = contracts.UsageInfo
