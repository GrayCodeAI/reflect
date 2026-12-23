package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

const (
	// maxAgentPromptBytes caps a sub-agent prompt so a single LLM-emitted
	// tool call cannot balloon memory with an enormous prompt.
	maxAgentPromptBytes = 256 * 1024 // 256KB
	// maxParallelAgentTasks caps how many sub-agents a single MultiAgent call
	// will fan out to, bounding goroutine and memory growth from an
	// LLM-supplied tasks array.
	maxParallelAgentTasks = 32
	// maxConcurrentAgentTasks bounds how many sub-agents of one MultiAgent call
	// run at once so we don't fire dozens of LLM calls simultaneously.
	maxConcurrentAgentTasks = 8
	// backgroundAgentHint tells the model how a background sub-agent's answer
	// reaches it.
	backgroundAgentHint = "Read the answer with WaitTasks before you finish: background sub-agents stop when your turn ends."
)

type AgentTool struct{}

// AgentInput is the typed input for AgentTool.
type AgentInput struct {
	Persona         string   `json:"persona"`
	Prompt          string   `json:"prompt"`
	Description     string   `json:"description"`
	SubagentType    string   `json:"subagent_type"`
	CapabilityMode  string   `json:"capability_mode"`
	Isolation       string   `json:"isolation"`
	Thoroughness    string   `json:"thoroughness"`
	CWD             string   `json:"cwd"`
	Model           string   `json:"model"`
	RunInBackground bool     `json:"run_in_background"`
	AgentID         string   `json:"agent_id"`
	ResumeFrom      string   `json:"resume_from"`
	RetryOf         string   `json:"retry_of"`
	Branch          string   `json:"branch,omitempty"`
	KeepWorktree    *bool    `json:"keep_worktree,omitempty"`
	PersistSession  *bool    `json:"persist_session,omitempty"`
	Sandbox         string   `json:"sandbox,omitempty"`
	ContextFiles    []string `json:"context_files,omitempty"`
}

func (AgentTool) Name() string      { return "Agent" }
func (AgentTool) RiskLevel() string { return "medium" }
func (AgentTool) Aliases() []string { return []string{"agent", "Task"} }
func (AgentTool) Description() string {
	return "Spawn an independent child session to handle a cleanly separable slice of work (e.g., implementing one feature/character/module in its own git worktree). " +
		"Keep task decomposition and architecture in the main thread — do not spawn sub-agents merely to break down a coupled task. " +
		"Write-capable children with isolation='worktree' preserve their branch and persist as resumable child sessions (/children, /resume, or resume_from)."
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (AgentTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"prompt":            {Type: "string", Description: "Task description for the sub-agent"},
			"description":       {Type: "string", Description: "Short human-readable label for the spawn (3–5 words)."},
			"persona":           {Type: "string", Description: "Name of an installed Reflect persona for this child."},
			"subagent_type":     {Type: "string", Enum: []interface{}{"explore", "plan", "general-purpose", "general"}, Description: "explore | plan | general-purpose (alias: general). Default: explore."},
			"capability_mode":   {Type: "string", Enum: []interface{}{"read-only", "read-write", "execute", "all"}, Description: "read-only | read-write | execute | all. Defaults from subagent_type when omitted."},
			"isolation":         {Type: "string", Enum: []interface{}{"none", "worktree"}, Description: "none | worktree. Mutually exclusive with cwd when worktree."},
			"thoroughness":      {Type: "string", Enum: []interface{}{"quick", "medium", "very-thorough"}, Description: "Explore only: quick | medium | very-thorough."},
			"cwd":               {Type: "string", Description: "Working directory for the sub-agent. Mutually exclusive with isolation=worktree."},
			"model":             {Type: "string", Description: "Optional model override for the sub-agent."},
			"run_in_background": {Type: "boolean", Description: "If true, spawn asynchronously and return an id. " + backgroundAgentHint},
			"agent_id":          {Type: "string", Description: "ID of a previous sub-agent to query status/result (legacy resume lookup)."},
			"resume_from":       {Type: "string", Description: "Child session ID to resume with full transcript and preserved worktree."},
			"retry_of":          {Type: "string", Description: "ID of a failed sub-agent to retry. Spawns a new agent with the same request."},
			"branch":            {Type: "string", Description: "Optional git branch name when isolation='worktree'."},
			"keep_worktree":     {Type: "boolean", Description: "Keep the git worktree and branch after completion (default: true for write-capable worktree children)."},
			"persist_session":   {Type: "boolean", Description: "Persist as a durable child session linked via ParentSessionID (default: true)."},
			"sandbox":           {Type: "string", Enum: []interface{}{"auto", "os", "bwrap", "seatbelt", "docker", "microsandbox", "off"}, Description: "Sandbox mode for child Bash commands: auto (enables bwrap/seatbelt when available), os (fail-closed), bwrap, seatbelt, docker (zero-trust container), microsandbox (microVM), or off."},
			"context_files":     {Type: "array", Description: "Optional spec/design/mockup/plan file paths to hand off to the child session.", Items: &SchemaProperty{Type: "string"}},
		},
		Required: []string{"prompt"},
	}
}

func (AgentTool) Parameters() map[string]interface{} {
	return agentSchema.ToJSONSchema()
}

// agentSchema is the single source of truth for Agent's input schema.
var agentSchema = AgentTool{}.Schema()

func (AgentTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[AgentInput]("Agent", input)
	if err != nil {
		return "", err
	}
	if len(p.Prompt) > maxAgentPromptBytes {
		return "", fmt.Errorf("agent prompt too large: %d bytes (max %d)", len(p.Prompt), maxAgentPromptBytes)
	}
	tc := GetToolContext(ctx)
	if tc == nil || tc.AgentSpawnFn == nil {
		return "", fmt.Errorf("agent spawning not configured")
	}

	// Resume/status lookup for a previous agent by ID.
	if p.AgentID != "" {
		if tc.BackgroundManager == nil {
			return "", fmt.Errorf("background agent manager not configured")
		}
		result, ok := tc.BackgroundManager.GetResult(p.AgentID)
		if ok {
			out := result.Output
			if result.Err != nil {
				out = strings.TrimSpace(result.Err.Error() + "\n" + out)
			}
			return agentEnvelopeWithID(p.AgentID, result.Result.Status, out), nil
		}
		if tc.BackgroundManager.IsRunning(p.AgentID) {
			elapsed := tc.BackgroundManager.Elapsed(p.AgentID)
			return fmt.Sprintf(`{"agent":"%s","status":"running","elapsed":"%s"}`, p.AgentID, elapsed), nil
		}
		return "", fmt.Errorf("agent_id %q not found", p.AgentID)
	}

	// Retry a failed agent with its original request.
	if p.RetryOf != "" {
		if tc.BackgroundManager == nil {
			return "", fmt.Errorf("background agent manager not configured")
		}
		result, ok := tc.BackgroundManager.GetResult(p.RetryOf)
		if !ok {
			return "", fmt.Errorf("retry_of %q not found or still running", p.RetryOf)
		}
		req := result.Request
		if req.Prompt == "" {
			req.Prompt = result.Prompt
		}
		id := fmt.Sprintf("retry-%d", time.Now().UnixNano())
		req.Background = true
		tc.BackgroundManager.Spawn(RunContext(ctx), id, req, tc.AgentSpawnFn)
		return fmt.Sprintf(`{"agent":"%s","retry_of":"%s","status":"running","message":"Retrying failed agent. %s"}`, id, p.RetryOf, backgroundAgentHint), nil
	}

	req := agentcontracts.SpawnRequest{
		Persona:        p.Persona,
		Prompt:         p.Prompt,
		Description:    p.Description,
		SubagentType:   p.SubagentType,
		CapabilityMode: p.CapabilityMode,
		Isolation:      p.Isolation,
		ResumeFrom:     p.ResumeFrom,
		CWD:            p.CWD,
		Model:          p.Model,
		Background:     p.RunInBackground,
		Thoroughness:   p.Thoroughness,
		Branch:         p.Branch,
		KeepWorktree:   p.KeepWorktree,
		PersistSession: p.PersistSession,
		Sandbox:        p.Sandbox,
		ContextFiles:   p.ContextFiles,
	}
	if _, err := req.Normalize(); err != nil {
		return "", err
	}

	if p.RunInBackground {
		if tc.BackgroundManager == nil {
			return "", fmt.Errorf("background agent manager not configured")
		}
		id := fmt.Sprintf("bg-%d", time.Now().UnixNano())
		tc.BackgroundManager.Spawn(RunContext(ctx), id, req, tc.AgentSpawnFn)
		return fmt.Sprintf(`{"agent":"%s","status":"running","message":"Sub-agent spawned in background. %s"}`, id, backgroundAgentHint), nil
	}

	res, err := tc.AgentSpawnFn(ctx, req)
	if err != nil && res.Output == "" && !res.WorktreeKept {
		return "", err
	}
	// After a failure, the model still gets what the sub-agent found and where
	// its unfinished work is.
	return agentEnvelopeFromResult(res), err
}

func agentEnvelopeWithID(id, status, output string) string {
	return agentEnvelopeFromResult(agentcontracts.SpawnResult{
		SubagentID: id,
		Status:     status,
		Output:     output,
	})
}

func agentEnvelopeFromResult(res agentcontracts.SpawnResult) string {
	out := res.Output
	if out == "" {
		out = res.Summary
	}
	id := res.ChildSessionID
	if id == "" {
		id = res.SubagentID
	}
	if id == "" {
		id = "sub-agent"
	}
	status := res.Status
	if status == "" {
		status = "success"
	}
	summary := out
	if len(summary) > 200 {
		summary = toolsafety.TruncateToUTF8Boundary(summary, 200)
	}
	env := struct {
		Agent          string `json:"agent"`
		ChildSessionID string `json:"child_session_id,omitempty"`
		Status         string `json:"status"`
		Summary        string `json:"summary"`
		TokensUsed     int    `json:"tokens_used"`
		FullOutput     string `json:"full_output"`
		WorktreePath   string `json:"worktree_path,omitempty"`
		WorktreeBranch string `json:"worktree_branch,omitempty"`
		WorktreeKept   bool   `json:"worktree_kept,omitempty"`
	}{
		Agent:          id,
		ChildSessionID: res.ChildSessionID,
		Status:         status,
		Summary:        summary,
		TokensUsed:     0,
		FullOutput:     out,
		WorktreePath:   res.WorktreePath,
		WorktreeBranch: res.WorktreeBranch,
		WorktreeKept:   res.WorktreeKept,
	}
	b, _ := json.Marshal(env)
	return string(b)
}

// MultiAgentTool spawns multiple independent child sessions in parallel.
type MultiAgentTool struct{}

func (MultiAgentTool) Name() string      { return "MultiAgent" }
func (MultiAgentTool) RiskLevel() string { return "high" }
func (MultiAgentTool) Aliases() []string { return []string{"multi_agent", "multiagent"} }
func (MultiAgentTool) Description() string {
	return "Spin off multiple independent child sessions in parallel once the main thread has settled the shared plan/interfaces (e.g., implementing separate characters, modules, or endpoints in isolated git worktrees). " +
		"Do not use to decompose a single coupled task — keep decomposition in the main thread."
}

// MultiAgentInput is the typed input for MultiAgentTool.
type MultiAgentInput struct {
	Tasks           []json.RawMessage `json:"tasks"`
	RunInBackground bool              `json:"run_in_background"`
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (MultiAgentTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"tasks": {
				Type: "array",
				Items: &SchemaProperty{
					OneOf: []SchemaProperty{
						{Type: "string"},
						{
							Type: "object",
							Properties: map[string]SchemaProperty{
								"prompt":          {Type: "string"},
								"subagent_type":   {Type: "string"},
								"persona":         {Type: "string"},
								"capability_mode": {Type: "string"},
								"isolation":       {Type: "string"},
								"thoroughness":    {Type: "string"},
								"description":     {Type: "string"},
								"model":           {Type: "string"},
								"cwd":             {Type: "string"},
								"branch":          {Type: "string"},
								"keep_worktree":   {Type: "boolean"},
								"persist_session": {Type: "boolean"},
								"sandbox":         {Type: "string"},
								"context_files":   {Type: "array", Items: &SchemaProperty{Type: "string"}},
							},
							Required: []string{"prompt"},
						},
					},
				},
			},
			"run_in_background": {Type: "boolean", Description: "If true, spawn all sub-agents in the background and return their ids. " + backgroundAgentHint},
		},
		Required: []string{"tasks"},
	}
}

func (MultiAgentTool) Parameters() map[string]interface{} {
	return multiAgentSchema.ToJSONSchema()
}

// multiAgentSchema is the single source of truth for MultiAgent's input schema.
var multiAgentSchema = MultiAgentTool{}.Schema()

func (MultiAgentTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[MultiAgentInput]("MultiAgent", input)
	if err != nil {
		return "", err
	}
	if len(p.Tasks) > maxParallelAgentTasks {
		return "", fmt.Errorf("too many tasks: %d (max %d)", len(p.Tasks), maxParallelAgentTasks)
	}

	reqs := make([]agentcontracts.SpawnRequest, 0, len(p.Tasks))
	for _, raw := range p.Tasks {
		req, err := parseMultiAgentTask(raw)
		if err != nil {
			return "", err
		}
		if len(req.Prompt) > maxAgentPromptBytes {
			return "", fmt.Errorf("task prompt too large: %d bytes (max %d)", len(req.Prompt), maxAgentPromptBytes)
		}
		if _, err := req.Normalize(); err != nil {
			return "", err
		}
		reqs = append(reqs, req)
	}

	tc := GetToolContext(ctx)
	if tc == nil || tc.AgentSpawnFn == nil {
		return "", fmt.Errorf("agent spawning not configured")
	}

	sem := make(chan struct{}, maxConcurrentAgentTasks)
	spawn := func(ctx context.Context, r agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return agentcontracts.SpawnResult{}, ctx.Err()
		}
		return tc.AgentSpawnFn(ctx, r)
	}

	if p.RunInBackground {
		if tc.BackgroundManager == nil {
			return "", fmt.Errorf("background agent manager not configured")
		}
		ids := make([]string, len(reqs))
		for i, req := range reqs {
			id := fmt.Sprintf("bg-%d-%d", time.Now().UnixNano(), i)
			req.Background = true
			tc.BackgroundManager.Spawn(RunContext(ctx), id, req, spawn)
			ids[i] = id
		}
		b, _ := json.Marshal(ids)
		return fmt.Sprintf(`{"agents":%s,"status":"running","message":"%d sub-agents spawned in background. %s"}`, string(b), len(ids), backgroundAgentHint), nil
	}

	type result struct {
		idx int
		res agentcontracts.SpawnResult
		err error
	}
	results := make([]result, len(reqs))
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Add(1)
		go func(idx int, r agentcontracts.SpawnRequest) {
			defer wg.Done()
			res, err := spawn(ctx, r)
			results[idx] = result{idx: idx, res: res, err: err}
		}(i, req)
	}
	wg.Wait()
	envelopes := make([]json.RawMessage, len(results))
	for i, r := range results {
		if r.err != nil {
			errRes := r.res
			errRes.Status = "error"
			errRes.Output = strings.TrimSpace(r.err.Error() + "\n" + errRes.Output)
			envelopes[i] = json.RawMessage(agentEnvelopeFromResult(errRes))
		} else {
			okRes := r.res
			if okRes.Status == "" {
				okRes.Status = "success"
			}
			envelopes[i] = json.RawMessage(agentEnvelopeFromResult(okRes))
		}
	}
	b, _ := json.Marshal(envelopes)
	return string(b), nil
}

func parseMultiAgentTask(raw json.RawMessage) (agentcontracts.SpawnRequest, error) {
	// String form: treat as explore prompt.
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return agentcontracts.SpawnRequest{Prompt: asString}, nil
	}
	var obj struct {
		Persona        string   `json:"persona"`
		Prompt         string   `json:"prompt"`
		Description    string   `json:"description"`
		SubagentType   string   `json:"subagent_type"`
		CapabilityMode string   `json:"capability_mode"`
		Isolation      string   `json:"isolation"`
		Thoroughness   string   `json:"thoroughness"`
		CWD            string   `json:"cwd"`
		Model          string   `json:"model"`
		Branch         string   `json:"branch"`
		KeepWorktree   *bool    `json:"keep_worktree"`
		PersistSession *bool    `json:"persist_session"`
		Sandbox        string   `json:"sandbox"`
		ContextFiles   []string `json:"context_files"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return agentcontracts.SpawnRequest{}, fmt.Errorf("invalid multi-agent task: %w", err)
	}
	return agentcontracts.SpawnRequest{
		Persona:        obj.Persona,
		Prompt:         obj.Prompt,
		Description:    obj.Description,
		SubagentType:   obj.SubagentType,
		CapabilityMode: obj.CapabilityMode,
		Isolation:      obj.Isolation,
		Thoroughness:   obj.Thoroughness,
		CWD:            obj.CWD,
		Model:          obj.Model,
		Branch:         obj.Branch,
		KeepWorktree:   obj.KeepWorktree,
		PersistSession: obj.PersistSession,
		Sandbox:        obj.Sandbox,
		ContextFiles:   obj.ContextFiles,
	}, nil
}
