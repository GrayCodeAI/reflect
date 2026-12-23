package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"

	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
)

// ToolState describes the lifecycle phase of one tool call.
type ToolState string

const (
	ToolStateValidating     ToolState = "validating"
	ToolStatePermissionWait ToolState = "permission_pending"
	ToolStateExecuting      ToolState = "executing"
	ToolStateCompleted      ToolState = "completed"
	ToolStateFailed         ToolState = "failed"
	ToolStateCancelled      ToolState = "cancelled"
	ToolStateTimedOut       ToolState = "timed_out"
)

// ToolTerminalReason explains why a tool call reached a terminal state.
type ToolTerminalReason string

const (
	ToolReasonCompleted       ToolTerminalReason = "completed"
	ToolReasonPermission      ToolTerminalReason = "permission_denied"
	ToolReasonApproval        ToolTerminalReason = "approval_denied"
	ToolReasonUnknown         ToolTerminalReason = "unknown_tool"
	ToolReasonTimeout         ToolTerminalReason = "timeout"
	ToolReasonCancelled       ToolTerminalReason = "cancelled"
	ToolReasonExecutionError  ToolTerminalReason = "execution_error"
	ToolReasonPipelineFailure ToolTerminalReason = "pipeline_failure"
)

// toolExecResult holds the output of a single tool execution.
type toolExecResult struct {
	tc     types.ToolCall
	tool   tool.Tool
	output string
	isErr  bool
	err    error
	span   *oteltrace.Span
	state  ToolState
	reason ToolTerminalReason
	// changes are the files the call changed.
	changes []FileChange
	// problems are syntax errors the call left in files, for the model.
	problems []string
}

// filePathArgKeys is the list of argument names that are conventionally
// file paths. Tools with non-standard names silently fall through and
// extractTargets returns an empty list. For a more robust extraction, see
// ExtractTargetsFromSchema which walks the tool's JSON Schema.
var filePathArgKeys = []string{"file_path", "path", "file", "destination"}

// extractTargets extracts file paths from a tool call's arguments using a
// hardcoded allowlist of conventional argument names. New tools with
// non-standard names fall through and produce no targets. For
// schema-aware extraction, see ExtractTargetsFromSchema.
func extractTargets(tc types.ToolCall) []string {
	var targets []string
	for _, key := range filePathArgKeys {
		if v, ok := tc.Arguments[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				targets = append(targets, s)
			}
		}
	}
	return targets
}

// filePathLikeKeySubstrings are substrings in JSON Schema property names that
// strongly suggest a file-path argument. Used by ExtractTargetsFromSchema to
// discover non-conventional argument names.
var filePathLikeKeySubstrings = []string{"path", "file", "dir", "destination", "target"}

func filePathPropertyPriority(name string) int {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "src"), strings.Contains(lower, "source"), strings.Contains(lower, "input"):
		return 0
	case strings.Contains(lower, "dst"), strings.Contains(lower, "dest"), strings.Contains(lower, "output"), strings.Contains(lower, "target"), strings.Contains(lower, "backup"):
		return 2
	default:
		return 1
	}
}

// ExtractTargetsFromSchema walks the tool's JSON Schema to discover file-path
// arguments in the tool call. It does this by:
//  1. Reading `parameters` (the JSON Schema map) to enumerate property names.
//  2. Selecting properties whose name contains a filePathLikeKeySubstrings
//     match (case-insensitive), or whose `description` field mentions a path
//     synonym.
//  3. Extracting the value of each selected property from tc.Arguments.
//
// Tools that don't follow the conventional {file_path, path, file, destination}
// naming can now have their file targets correctly extracted.
func ExtractTargetsFromSchema(t tool.Tool, tc types.ToolCall) []string {
	var targets []string
	params := t.Parameters()
	props, _ := params["properties"].(map[string]interface{})
	if props == nil {
		// Fall back to the conventional allowlist if the tool doesn't expose
		// a JSON Schema (e.g. an LLM-emitted tool or a tests-only stub).
		return extractTargets(tc)
	}
	propNames := make([]string, 0, len(props))
	for propName := range props {
		propNames = append(propNames, propName)
	}
	slices.SortStableFunc(propNames, func(a, b string) int {
		pa, pb := filePathPropertyPriority(a), filePathPropertyPriority(b)
		if pa != pb {
			return pa - pb
		}
		return strings.Compare(a, b)
	})
	for _, propName := range propNames {
		propDef := props[propName]
		propNameLower := strings.ToLower(propName)
		// Convention 1: property name contains a file-path substring.
		nameMatches := false
		for _, sub := range filePathLikeKeySubstrings {
			if strings.Contains(propNameLower, sub) {
				nameMatches = true
				break
			}
		}
		// Convention 2: property description mentions "path", "file", or
		// "directory" — strong signal of a file-path argument.
		descMatches := false
		if pd, ok := propDef.(map[string]interface{}); ok {
			if desc, ok := pd["description"].(string); ok {
				dl := strings.ToLower(desc)
				if strings.Contains(dl, "path") || strings.Contains(dl, "file") || strings.Contains(dl, "directory") {
					descMatches = true
				}
			}
		}
		if !nameMatches && !descMatches {
			continue
		}
		// Type must be a string for us to treat it as a file path.
		if pd, ok := propDef.(map[string]interface{}); ok {
			if typ, ok := pd["type"].(string); ok && typ != "string" {
				continue
			}
		}
		v, ok := tc.Arguments[propName]
		if !ok {
			continue
		}
		if s, ok := v.(string); ok && s != "" {
			targets = append(targets, s)
		}
	}
	return targets
}

const (
	maxConcurrentReadOnlyToolCalls        = 8
	maxConcurrentNetworkReadOnlyToolCalls = 3
)

type indexedToolCall struct {
	index int
	tc    types.ToolCall
}

// executeToolCalls runs all tool calls and returns results.
func (s *Session) executeToolCalls(ctx context.Context, toolCalls []types.ToolCall, ch chan<- StreamEvent, turnCount int, intentText string) []toolExecResult {
	if s.Tools() == nil {
		return nil
	}
	return s.Tools().ExecuteAll(ctx, toolCalls, ch, turnCount, intentText)
}

func isNetworkReadOnlyTool(name string) bool {
	switch strings.ToLower(name) {
	case "websearch", "web_search", "webfetch", "web_fetch", "toolsearch", "tool_search":
		return true
	default:
		return false
	}
}

// RunUserShellCommand runs a user-initiated shell command through the same
// permission, approval, timeout, retry, truncation, hook,
// and post-processing path used by model-initiated Bash tool calls.
func (s *Session) RunUserShellCommand(ctx context.Context, command string, timeoutSeconds int) (string, bool) {
	result := s.RunUserShellCommandResult(ctx, command, timeoutSeconds)
	return result.Output, result.IsError
}

// ShellCommandResult distinguishes failed commands from denied tool calls so
// test/lint commands can offer repair feedback without treating denials as code defects.
type ShellCommandResult struct {
	Output        string
	IsError       bool
	CommandFailed bool
}

// RunUserShellCommandResult includes the process failure status alongside output.
func (s *Session) RunUserShellCommandResult(ctx context.Context, command string, timeoutSeconds int) ShellCommandResult {
	if ctx == nil {
		ctx = context.Background()
	}
	args := map[string]interface{}{"command": command}
	if timeoutSeconds > 0 {
		args["timeout"] = timeoutSeconds
	}
	ch := make(chan StreamEvent, 4)
	result := s.executeSingleToolWithTool(ctx, types.ToolCall{
		ID:        "slash-bash",
		Name:      "Bash",
		Arguments: args,
	}, tool.BashTool{}, ch, 0, command)
	var exitErr *exec.ExitError
	return ShellCommandResult{Output: result.output, IsError: result.isErr, CommandFailed: errors.As(result.err, &exitErr)}
}

// executeSingleTool runs one tool call with permission checks and all post-processing.
func (s *Session) executeSingleTool(ctx context.Context, tc types.ToolCall, ch chan<- StreamEvent, turnCount int, intentText string) toolExecResult {
	return s.executeSingleToolWithTool(ctx, tc, nil, ch, turnCount, intentText)
}

func (s *Session) executeSingleToolWithTool(ctx context.Context, tc types.ToolCall, override tool.Tool, ch chan<- StreamEvent, turnCount int, intentText string) toolExecResult {
	if s.Tools() == nil {
		msg := "session tool service is not initialized"
		ch <- StreamEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Content: msg, ToolState: ToolStateFailed}
		return toolExecResult{tc: tc, output: msg, isErr: true, err: fmt.Errorf("%s", msg)}
	}
	core := s.Tools().ExecuteOne(ctx, tc, override, ch, turnCount, intentText)
	processed := s.Tools().PostProcess(ctx, core, turnCount, intentText, s.ContextWindowSize())
	return s.Tools().CompleteResult(ctx, processed, ch)
}
