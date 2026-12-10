package atif

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Validate checks a trajectory against the ATIF schema shape: pinned
// version acceptance range, sequential step IDs, source enum, tool-call /
// observation correlation, and content-part well-formedness. It mirrors the
// checks Harbor's validator documents (schema, sequential IDs, tool-call
// references) without checking that referenced media files exist on disk.
func Validate(traj Trajectory) error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if !slices.Contains(SupportedVersions, traj.SchemaVersion) {
		fail("schema_version %q is not supported (exporter pins %s; validator accepts %s…%s)",
			traj.SchemaVersion, PinnedVersion, SupportedVersions[0], SupportedVersions[len(SupportedVersions)-1])
	}
	if strings.TrimSpace(traj.Agent.Name) == "" {
		fail("agent.name is required")
	}
	if strings.TrimSpace(traj.Agent.Version) == "" {
		fail("agent.version is required")
	}
	if len(traj.Steps) == 0 {
		fail("steps must contain at least one step")
	}

	for i, st := range traj.Steps {
		at := fmt.Sprintf("step %d (index %d)", st.StepID, i+1)
		if st.StepID != i+1 {
			fail("%s: step_id must be sequential starting at 1, got %d", at, st.StepID)
		}
		switch st.Source {
		case "system", "user", "agent":
		default:
			fail("%s: source %q must be system, user, or agent", at, st.Source)
		}
		if len(st.Message) == 0 || !json.Valid(st.Message) {
			fail("%s: message is required and must be valid JSON (string or content parts)", at)
		} else if err := validateRawContent(st.Message); err != nil {
			fail("%s: message: %v", at, err)
		}
		if st.Source != "agent" {
			if len(st.ToolCalls) > 0 {
				fail("%s: tool_calls are only allowed on agent steps", at)
			}
			if st.Metrics != nil {
				fail("%s: metrics are only allowed on agent steps", at)
			}
			if st.ReasoningContent != "" {
				fail("%s: reasoning_content is only allowed on agent steps", at)
			}
			if st.Source == "user" && st.Observation != nil {
				fail("%s: observation is not allowed on user steps", at)
			}
		}
		if st.LLMCallCount != nil {
			if *st.LLMCallCount < 0 {
				fail("%s: llm_call_count must be >= 0", at)
			}
			if *st.LLMCallCount == 0 && st.Source == "agent" && (st.Metrics != nil || st.ReasoningContent != "") {
				fail("%s: llm_call_count=0 (non-LLM dispatch) steps must not carry metrics or reasoning_content", at)
			}
		}

		callIDs := map[string]bool{}
		for _, tc := range st.ToolCalls {
			if tc.ToolCallID == "" {
				fail("%s: tool_call_id is required", at)
			}
			if tc.FunctionName == "" {
				fail("%s: function_name is required for tool call %q", at, tc.ToolCallID)
			}
			if tc.Arguments == nil {
				fail("%s: arguments for tool call %q must be a JSON object (use {} when empty)", at, tc.ToolCallID)
			}
			if callIDs[tc.ToolCallID] {
				fail("%s: duplicate tool_call_id %q", at, tc.ToolCallID)
			}
			callIDs[tc.ToolCallID] = true
		}
		if st.Observation != nil {
			if len(st.Observation.Results) == 0 {
				fail("%s: observation.results must be non-empty when observation is present", at)
			}
			seen := map[string]bool{}
			for _, r := range st.Observation.Results {
				if r.SourceCallID != "" {
					if !callIDs[r.SourceCallID] {
						fail("%s: observation source_call_id %q does not match any tool_call in this step", at, r.SourceCallID)
					}
					if seen[r.SourceCallID] {
						fail("%s: duplicate observation for source_call_id %q", at, r.SourceCallID)
					}
					seen[r.SourceCallID] = true
				}
				if len(r.Content) > 0 {
					if !json.Valid(r.Content) {
						fail("%s: observation content is not valid JSON", at)
					} else if err := validateRawContent(r.Content); err != nil {
						fail("%s: observation content: %v", at, err)
					}
				}
			}
		}
		if st.Metrics != nil {
			validateMetrics(at, st.Metrics.PromptTokens, st.Metrics.CompletionTokens, st.Metrics.CachedTokens, fail)
		}
	}

	if fm := traj.FinalMetrics; fm != nil {
		validateMetrics("final_metrics", fm.TotalPromptTokens, fm.TotalCompletionTokens, fm.TotalCachedTokens, fail)
		if fm.TotalSteps != nil && *fm.TotalSteps < 0 {
			fail("final_metrics.total_steps must be >= 0")
		}
	}
	return errors.Join(errs...)
}

func validateMetrics(at string, prompt, completion, cached *int, fail func(string, ...any)) {
	for name, v := range map[string]*int{"prompt_tokens": prompt, "completion_tokens": completion, "cached_tokens": cached} {
		if v != nil && *v < 0 {
			fail("%s: %s must be >= 0", at, name)
		}
	}
	if prompt != nil && cached != nil && *cached > *prompt {
		fail("%s: cached_tokens (%d) must be a subset of prompt_tokens (%d)", at, *cached, *prompt)
	}
}

var imageMediaTypes = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
}

var audioMediaTypes = map[string]bool{
	"audio/wav": true, "audio/mpeg": true, "audio/mp4": true, "audio/aac": true,
	"audio/ogg": true, "audio/flac": true, "audio/webm": true, "audio/aiff": true,
	// Common producer aliases Harbor consumers normalize (RFC v1.8).
	"audio/mp3": true, "audio/mpga": true, "audio/x-mpeg": true,
	"audio/x-wav": true, "audio/wave": true, "audio/vnd.wave": true,
	"audio/x-aac": true, "audio/x-flac": true, "audio/x-aiff": true,
	"audio/x-m4a": true, "audio/m4a": true,
}

func validateRawContent(raw json.RawMessage) error {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return nil
	}
	var parts []ContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return fmt.Errorf("must be a string or an array of content parts")
	}
	if len(parts) == 0 {
		return fmt.Errorf("content parts array must be non-empty")
	}
	for i, p := range parts {
		switch p.Type {
		case "text":
			if p.Source != nil {
				return fmt.Errorf("part %d: text parts must not carry a source", i)
			}
		case "image":
			if p.Source == nil || !imageMediaTypes[p.Source.MediaType] || p.Source.Path == "" {
				return fmt.Errorf("part %d: image parts require an image source (media_type + path)", i)
			}
		case "audio":
			if p.Source == nil || !audioMediaTypes[p.Source.MediaType] || p.Source.Path == "" {
				return fmt.Errorf("part %d: audio parts require an audio source (media_type + path)", i)
			}
			if p.Source.DurationSec != nil && *p.Source.DurationSec < 0 {
				return fmt.Errorf("part %d: duration_sec must be >= 0", i)
			}
		default:
			return fmt.Errorf("part %d: type %q must be text, image, or audio", i, p.Type)
		}
	}
	return nil
}

// Parse decodes and validates one ATIF JSON document.
func Parse(data []byte) (Trajectory, error) {
	var traj Trajectory
	if err := json.Unmarshal(data, &traj); err != nil {
		return traj, fmt.Errorf("atif: decode: %w", err)
	}
	if err := Validate(traj); err != nil {
		return traj, err
	}
	return traj, nil
}

// Marshal renders a trajectory as indented JSON after validation, so a
// malformed export fails in-process instead of on disk.
func Marshal(traj Trajectory) ([]byte, error) {
	if err := Validate(traj); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(traj, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("atif: marshal: %w", err)
	}
	return append(data, '\n'), nil
}
