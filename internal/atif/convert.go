package atif

import (
	"encoding/json"
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// ConvertOptions carries trajectory-level metadata the message list itself
// does not know. Nil metric pointers mean "unknown" and are omitted.
type ConvertOptions struct {
	SessionID        string
	TrajectoryID     string
	AgentName        string // default "reflect"
	AgentVersion     string // default "unknown"
	ModelName        string
	PromptTokens     *int
	CompletionTokens *int
	CachedTokens     *int
	CostUSD          *float64
	Notes            string
	Extra            map[string]any
	ToolDefinitions  []json.RawMessage
}

// FromMessages converts a Reflect conversation (RelayMessage shape, as
// persisted in session transcripts) to a pinned ATIF-v1.8 trajectory.
//
// Mapping:
//   - system/user/assistant roles become system/user/agent steps;
//   - tool results (a user-role message carrying ToolResults, or a
//     role=="tool" message) attach as the observation of the preceding
//     agent step, per ATIF's one-step-per-LLM-turn shape;
//   - assistant Thinking becomes reasoning_content;
//   - malformed tool-call arguments become {} with an extra marker
//     (raw provider bytes are never copied into the export);
//   - multimodal parts other than text are counted in step extra, since
//     ATIF references media by file path and Reflect transcripts may hold
//     inline data URIs that have no stable path to reference.
func FromMessages(msgs []types.RelayMessage, opts ConvertOptions) (Trajectory, error) {
	traj := Trajectory{
		SchemaVersion: PinnedVersion,
		SessionID:     opts.SessionID,
		TrajectoryID:  opts.TrajectoryID,
		Agent: Agent{
			Name:            opts.AgentName,
			Version:         opts.AgentVersion,
			ModelName:       opts.ModelName,
			Extra:           opts.Extra,
			ToolDefinitions: opts.ToolDefinitions,
		},
		Notes: opts.Notes,
	}
	if traj.Agent.Name == "" {
		traj.Agent.Name = "reflect"
	}
	if traj.Agent.Version == "" {
		traj.Agent.Version = "unknown"
	}

	pending := -1 // index of last agent step awaiting observation results
	appendStep := func(st Step) int {
		st.StepID = len(traj.Steps) + 1
		traj.Steps = append(traj.Steps, st)
		return len(traj.Steps) - 1
	}
	attachObservation := func(results []ObservationResult) {
		if pending < 0 {
			appendStep(Step{Source: "system", Message: TextRaw(""), Observation: &Observation{Results: results}})
			return
		}
		obs := traj.Steps[pending].Observation
		if obs == nil {
			obs = &Observation{}
			traj.Steps[pending].Observation = obs
		}
		obs.Results = append(obs.Results, results...)
	}

	for _, msg := range msgs {
		if len(msg.ToolResults) > 0 {
			results := make([]ObservationResult, 0, len(msg.ToolResults))
			for _, tr := range msg.ToolResults {
				r := ObservationResult{SourceCallID: tr.ToolUseID, Content: TextRaw(tr.Content)}
				if tr.IsError {
					r.Extra = map[string]any{"reflect_is_error": true}
				}
				results = append(results, r)
			}
			attachObservation(results)
			if msg.Content == "" {
				continue
			}
			// A tool-result message that also carries prose keeps the prose
			// as its own user step below.
		}

		text, media := messageText(msg)
		st := Step{Message: TextRaw(text)}
		if media > 0 {
			st.Extra = map[string]any{"reflect_non_text_parts": media}
		}
		switch msg.Role {
		case "system":
			st.Source = "system"
			appendStep(st)
			pending = -1
		case "tool":
			// Bare tool-role content: observation for the pending agent step.
			r := ObservationResult{Content: TextRaw(text)}
			if pending >= 0 && len(traj.Steps[pending].ToolCalls) == 1 {
				r.SourceCallID = traj.Steps[pending].ToolCalls[0].ToolCallID
			}
			attachObservation([]ObservationResult{r})
			pending = -1
		case "assistant":
			st.Source = "agent"
			st.ModelName = opts.ModelName
			st.ReasoningContent = msg.Thinking
			for i, tc := range msg.ToolUse {
				id := tc.ID
				if id == "" {
					id = fmt.Sprintf("call-%d-%d", len(traj.Steps)+1, i+1)
				}
				args, unparseable := toolArguments(tc)
				call := ToolCall{ToolCallID: id, FunctionName: tc.Name, Arguments: args}
				if unparseable {
					call.Extra = map[string]any{"reflect_arguments_unparseable": true}
				}
				st.ToolCalls = append(st.ToolCalls, call)
			}
			pending = appendStep(st)
			if len(st.ToolCalls) == 0 {
				pending = -1
			}
		case "user", "":
			st.Source = "user"
			appendStep(st)
			pending = -1
		default:
			st.Source = "user"
			if st.Extra == nil {
				st.Extra = map[string]any{}
			}
			st.Extra["reflect_role"] = msg.Role
			appendStep(st)
			pending = -1
		}
	}

	if len(traj.Steps) == 0 {
		return traj, fmt.Errorf("atif: cannot export an empty conversation")
	}
	steps := len(traj.Steps)
	traj.FinalMetrics = &FinalMetrics{
		TotalPromptTokens:     opts.PromptTokens,
		TotalCompletionTokens: opts.CompletionTokens,
		TotalCachedTokens:     opts.CachedTokens,
		TotalCostUSD:          opts.CostUSD,
		TotalSteps:            intPtr(steps),
	}
	return traj, nil
}

func toolArguments(tc types.ToolCall) (map[string]any, bool) {
	if tc.Arguments != nil {
		return tc.Arguments, false
	}
	if len(tc.RawArguments) > 0 {
		var m map[string]any
		if err := json.Unmarshal(tc.RawArguments, &m); err == nil && m != nil {
			return m, false
		}
		return map[string]any{}, true
	}
	return map[string]any{}, false
}

// messageText flattens a RelayMessage to text and counts non-text parts.
func messageText(msg types.RelayMessage) (string, int) {
	text := msg.Content
	media := 0
	for _, p := range msg.ContentParts {
		switch p.Type {
		case "text":
			text += p.Text
		default:
			media++
		}
	}
	media += len(msg.Images)
	return text, media
}

// ToMessages converts a validated ATIF trajectory back to Reflect
// conversation messages for import-seeding a new session. Observations
// become following user-role tool-result messages. Media parts have no
// text form and are dropped (see WarningFilesNotRestored).
func ToMessages(traj Trajectory) ([]types.RelayMessage, error) {
	if err := Validate(traj); err != nil {
		return nil, err
	}
	var msgs []types.RelayMessage
	for _, st := range traj.Steps {
		text, err := TextFromRaw(st.Message)
		if err != nil {
			return nil, fmt.Errorf("atif: step %d: %w", st.StepID, err)
		}
		switch st.Source {
		case "system":
			msgs = append(msgs, types.RelayMessage{Role: "system", Content: text})
		case "user":
			msgs = append(msgs, types.RelayMessage{Role: "user", Content: text})
		case "agent":
			m := types.RelayMessage{Role: "assistant", Content: text, Thinking: st.ReasoningContent}
			for _, tc := range st.ToolCalls {
				m.ToolUse = append(m.ToolUse, types.ToolCall{ID: tc.ToolCallID, Name: tc.FunctionName, Arguments: tc.Arguments})
			}
			msgs = append(msgs, m)
			if st.Observation != nil && len(st.Observation.Results) > 0 {
				trm := types.RelayMessage{Role: "user"}
				for _, r := range st.Observation.Results {
					content, err := TextFromRaw(r.Content)
					if err != nil {
						return nil, fmt.Errorf("atif: step %d observation: %w", st.StepID, err)
					}
					tr := types.ToolResult{ToolUseID: r.SourceCallID, Content: content}
					if v, ok := r.Extra["reflect_is_error"].(bool); ok && v {
						tr.IsError = true
					}
					trm.ToolResults = append(trm.ToolResults, tr)
				}
				msgs = append(msgs, trm)
			}
		}
	}
	return msgs, nil
}
