// Package atif implements a minimal exporter, validator, and importer for
// ATIF (Agent Trajectory Interchange Format) trajectories.
//
// Pinned version: ATIF-v1.8. Harbor's documentation (fetched 2026-12-10 from
// https://docs.harborframework.com/agents/atif) states "Harbor's current
// format is ATIF-v1.8" and that Harbor accepts ATIF-v1.0 through ATIF-v1.8.
// Reflect's exporter emits only ATIF-v1.8 (see PinnedVersion); the validator
// accepts the documented v1.0–v1.8 range so imported trajectories from older
// Harbor versions still validate, and rejects anything newer.
//
// This package reimplements the public ATIF JSON format from its
// specification. It copies no Harbor code (Harbor is Apache-2.0; concepts
// only per plan docs/plans/top20-p1-atif-evals.md).
package atif

import (
	"encoding/json"
	"fmt"
	"strings"
)

// PinnedVersion is the only ATIF version Reflect's exporter emits.
const PinnedVersion = "ATIF-v1.8"

// SupportedVersions is the documented Harbor acceptance range whose shape
// this validator understands. Export never emits anything but PinnedVersion.
var SupportedVersions = []string{
	"ATIF-v1.0", "ATIF-v1.1", "ATIF-v1.2", "ATIF-v1.3",
	"ATIF-v1.4", "ATIF-v1.5", "ATIF-v1.6", "ATIF-v1.7", "ATIF-v1.8",
}

// WarningFilesNotRestored is printed by import-seed: an ATIF trajectory
// carries conversation content, not the original run's workspace files.
const WarningFilesNotRestored = "warning: files/artifacts from the original run were not restored (conversation only)"

// Agent identifies the agent system that produced a trajectory.
type Agent struct {
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	ModelName       string            `json:"model_name,omitempty"`
	Extra           map[string]any    `json:"extra,omitempty"`
	ToolDefinitions []json.RawMessage `json:"tool_definitions,omitempty"`
}

// Trajectory is one ATIF document.
type Trajectory struct {
	SchemaVersion string         `json:"schema_version"`
	SessionID     string         `json:"session_id,omitempty"`
	TrajectoryID  string         `json:"trajectory_id,omitempty"`
	Agent         Agent          `json:"agent"`
	Steps         []Step         `json:"steps"`
	FinalMetrics  *FinalMetrics  `json:"final_metrics,omitempty"`
	Notes         string         `json:"notes,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
}

// FinalMetrics aggregates token/cost/step counts over a trajectory.
type FinalMetrics struct {
	TotalPromptTokens     *int           `json:"total_prompt_tokens,omitempty"`
	TotalCompletionTokens *int           `json:"total_completion_tokens,omitempty"`
	TotalCachedTokens     *int           `json:"total_cached_tokens,omitempty"`
	TotalCostUSD          *float64       `json:"total_cost_usd,omitempty"`
	TotalSteps            *int           `json:"total_steps,omitempty"`
	Extra                 map[string]any `json:"extra,omitempty"`
}

// Step is one ordered interaction. Message is a JSON string, or a JSON
// array of ContentPart objects (v1.6+ multimodal).
type Step struct {
	StepID           int             `json:"step_id"`
	Timestamp        string          `json:"timestamp,omitempty"`
	Source           string          `json:"source"` // system | user | agent
	ModelName        string          `json:"model_name,omitempty"`
	Message          json.RawMessage `json:"message"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	Observation      *Observation    `json:"observation,omitempty"`
	Metrics          *Metrics        `json:"metrics,omitempty"`
	Extra            map[string]any  `json:"extra,omitempty"`
	LLMCallCount     *int            `json:"llm_call_count,omitempty"`
	IsCopiedContext  bool            `json:"is_copied_context,omitempty"`
}

// ToolCall is one structured agent action.
type ToolCall struct {
	ToolCallID   string         `json:"tool_call_id"`
	FunctionName string         `json:"function_name"`
	Arguments    map[string]any `json:"arguments"`
	Extra        map[string]any `json:"extra,omitempty"`
}

// Observation carries environment feedback for a step.
type Observation struct {
	Results []ObservationResult `json:"results"`
}

// ObservationResult is feedback for one tool call (or a system action when
// SourceCallID is empty).
type ObservationResult struct {
	SourceCallID string          `json:"source_call_id,omitempty"`
	Content      json.RawMessage `json:"content,omitempty"` // JSON string or ContentPart array
	Extra        map[string]any  `json:"extra,omitempty"`
}

// Metrics holds per-step token/cost counts. All fields optional; pointers
// distinguish "unset" from zero.
type Metrics struct {
	PromptTokens     *int           `json:"prompt_tokens,omitempty"`
	CompletionTokens *int           `json:"completion_tokens,omitempty"`
	CachedTokens     *int           `json:"cached_tokens,omitempty"`
	CostUSD          *float64       `json:"cost_usd,omitempty"`
	Extra            map[string]any `json:"extra,omitempty"`
}

// ContentPart is one text/image/audio fragment of a multimodal message
// (ATIF v1.6+, audio added in v1.8).
type ContentPart struct {
	Type   string       `json:"type"` // text | image | audio
	Text   string       `json:"text,omitempty"`
	Source *MediaSource `json:"source,omitempty"`
}

// MediaSource locates image/audio bytes stored beside the trajectory.
type MediaSource struct {
	MediaType   string   `json:"media_type"`
	Path        string   `json:"path"`
	DurationSec *float64 `json:"duration_sec,omitempty"`
}

// TextRaw marshals s as an ATIF message/content JSON string.
func TextRaw(s string) json.RawMessage {
	data, _ := json.Marshal(s)
	return data
}

// TextFromRaw renders an ATIF message/content raw value as plain text:
// JSON strings pass through, content-part arrays join their text parts.
func TextFromRaw(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var parts []ContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("atif: message is neither string nor content parts: %w", err)
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String(), nil
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
