package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// HookBridgeCoordinator wires Claude Code and Codex hooks.json bridges onto a
// Session's ToolPipeline (PreToolUse & PostToolUse) and logs events to the journal.
// It also holds the Markdown hooks of the project and the user.
type HookBridgeCoordinator struct {
	mu      sync.RWMutex
	session *Session
	set     *hooks.HookBridgeSet
	files   []hooks.Hook
}

func newHookBridgeCoordinator(sess *Session, projectDir string) *HookBridgeCoordinator {
	return &HookBridgeCoordinator{
		session: sess,
		set:     hooks.LoadHookBridgeSet(projectDir),
		files:   hooks.LoadFileHooks(projectDir),
	}
}

// Reload rediscovers trusted hook configs for projectDir.
func (c *HookBridgeCoordinator) Reload(projectDir string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.set = hooks.LoadHookBridgeSet(projectDir)
	c.files = hooks.LoadFileHooks(projectDir)
	c.mu.Unlock()
}

// share gives a sub-agent's session the same hooks.
func (c *HookBridgeCoordinator) share(child *HookBridgeCoordinator) {
	set, files := c.activeSet(), c.FileHooks()
	child.mu.Lock()
	child.set, child.files = set, files
	child.mu.Unlock()
}

// FileHooks returns the Markdown hooks in force.
func (c *HookBridgeCoordinator) FileHooks() []hooks.Hook {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.files
}

// SetBridgeConfig replaces the active HookBridgeSet (useful for tests & profiles).
func (c *HookBridgeCoordinator) SetBridgeSet(set *hooks.HookBridgeSet) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.set = set
	c.mu.Unlock()
}

func (c *HookBridgeCoordinator) activeSet() *hooks.HookBridgeSet {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.set
}

// PreInterceptor runs configured PreToolUse hooks and short-circuits on deny/stop.
func (c *HookBridgeCoordinator) PreInterceptor() tool.InterceptFn {
	return tool.InterceptFn(func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		set := c.activeSet()
		if !set.HasHooks("PreToolUse") {
			return next()
		}
		j := c.sessionJournal()
		hookLabel := "bridge:PreToolUse:" + req.Call.Name
		if j != nil {
			j.AppendHookInvoked(hookLabel)
		}
		merged := set.Run(ctx, "PreToolUse", req.Call.Name, map[string]any{
			"session_id": c.sessionID(),
			"tool_name":  req.Call.Name,
			"tool_input": req.Call.Arguments,
			"cwd":        set.ProjectDir,
		})
		if merged.Decision == "deny" || merged.Stop {
			reason := merged.Reason
			if reason == "" {
				reason = merged.StopReason
			}
			if reason == "" {
				reason = "blocked by PreToolUse hook"
			}
			if j != nil {
				j.AppendHookResult(hookLabel, reason)
			}
			return tool.ShortCircuitDeny(reason)
		}
		if j != nil {
			j.AppendHookResult(hookLabel, "")
		}
		return next()
	})
}

// PostInterceptor runs configured PostToolUse hooks and folds additionalContext
// or blocking errors onto res.Output.
func (c *HookBridgeCoordinator) PostInterceptor() tool.InterceptFn {
	return tool.InterceptFn(func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		set := c.activeSet()
		if !set.HasHooks("PostToolUse") || res == nil {
			return next()
		}
		j := c.sessionJournal()
		hookLabel := "bridge:PostToolUse:" + req.Call.Name
		if j != nil {
			j.AppendHookInvoked(hookLabel)
		}
		merged := set.Run(ctx, "PostToolUse", req.Call.Name, map[string]any{
			"session_id":    c.sessionID(),
			"tool_name":     req.Call.Name,
			"tool_input":    req.Call.Arguments,
			"tool_response": res.Output,
			"is_error":      res.IsError,
			"cwd":           set.ProjectDir,
		})
		if err := next(); err != nil {
			return err
		}
		var extras []string
		extras = append(extras, merged.AdditionalContext...)
		extras = append(extras, merged.SystemMessages...)
		if merged.Decision == "deny" || merged.Stop {
			res.IsError = true
			msg := merged.Reason
			if msg == "" {
				msg = merged.StopReason
			}
			if msg != "" {
				extras = append(extras, "Hook blocked: "+msg)
			}
			if j != nil {
				j.AppendHookResult(hookLabel, msg)
			}
		} else if j != nil {
			j.AppendHookResult(hookLabel, "")
		}
		if len(extras) > 0 {
			note := "<system-reminder>\n" + strings.Join(extras, "\n\n") + "\n</system-reminder>"
			if res.Output == "" {
				res.Output = note
			} else {
				res.Output += "\n\n" + note
			}
		}
		return nil
	})
}

func (c *HookBridgeCoordinator) sessionJournal() interface {
	AppendHookInvoked(string)
	AppendHookResult(string, string)
} {
	if c == nil || c.session == nil || c.session.Persistence() == nil {
		return nil
	}
	return c.session.Persistence().Journal()
}

func (c *HookBridgeCoordinator) sessionID() string {
	if c == nil || c.session == nil {
		return ""
	}
	return c.session.SessionID()
}

// HookNames describes the hooks of this session, one per line of a list.
func (s *Session) HookNames() []string {
	s.mu.RLock()
	named := slices.Clone(s.pluginHooks)
	s.mu.RUnlock()
	var names []string
	for _, h := range append(named, s.hookBridge.FileHooks()...) {
		names = append(names, fmt.Sprintf("%s: %s", h.Event, h.Name))
	}
	set := s.hookBridge.activeSet()
	// These are the events that settings files can hook into.
	for _, event := range []string{"PreToolUse", "PostToolUse"} {
		for _, group := range set.Entries[event] {
			for _, h := range group.Hooks {
				names = append(names, fmt.Sprintf("%s: %s (%s)", event, h.Command, h.SourceFile))
			}
		}
	}
	return names
}
