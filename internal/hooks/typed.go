package hooks

import "context"

// ToolEvent is the typed view of a pre/post-tool hook envelope. It decodes
// the standard payload keys written by the engine ("tool", "args",
// "output", "is_err", plus any file-path key) so hook authors do not have
// to dig through map[string]interface{} themselves.
type ToolEvent struct {
	Envelope EventEnvelope
	Tool     string
	Args     map[string]interface{}
	Output   string
	IsErr    bool
	// Path is the edited file path when the payload carries one, else "".
	Path string
}

// ToolEventFromEnvelope decodes env into a ToolEvent. Missing or mistyped
// payload keys degrade to zero values instead of failing.
func ToolEventFromEnvelope(env EventEnvelope) ToolEvent {
	ev := ToolEvent{Envelope: env}
	if env.Payload == nil {
		return ev
	}
	if v, ok := env.Payload["tool"].(string); ok {
		ev.Tool = v
	}
	if v, ok := env.Payload["args"].(map[string]interface{}); ok {
		ev.Args = v
	}
	if v, ok := env.Payload["output"].(string); ok {
		ev.Output = v
	}
	if v, ok := env.Payload["is_err"].(bool); ok {
		ev.IsErr = v
	}
	ev.Path = extractEditedFilePath(env.Payload)
	return ev
}

// ToolHookFn handles a typed tool-lifecycle event. Returning an error is
// fail-open like every other hook: it is logged and remaining hooks run.
type ToolHookFn func(ctx context.Context, ev ToolEvent) error

func toolHook(name string, event EventType, priority int, fn ToolHookFn) Hook {
	return Hook{
		Name:     name,
		Event:    event,
		Priority: priority,
		FnV2: func(ctx context.Context, env EventEnvelope) error {
			return fn(ctx, ToolEventFromEnvelope(env))
		},
	}
}

// OnBeforeTool registers fn for EventPreTool on this registry. A nil fn
// registers nothing.
func (r *Registry) OnBeforeTool(name string, priority int, fn ToolHookFn) {
	if fn == nil {
		return
	}
	r.Register(toolHook(name, EventPreTool, priority, fn))
}

// OnAfterTool registers fn for EventPostTool on this registry. A nil fn
// registers nothing.
func (r *Registry) OnAfterTool(name string, priority int, fn ToolHookFn) {
	if fn == nil {
		return
	}
	r.Register(toolHook(name, EventPostTool, priority, fn))
}

// OnToolFailure registers fn for EventPostToolFailure on this registry. A
// nil fn registers nothing.
func (r *Registry) OnToolFailure(name string, priority int, fn ToolHookFn) {
	if fn == nil {
		return
	}
	r.Register(toolHook(name, EventPostToolFailure, priority, fn))
}

// OnBeforeTool registers fn for EventPreTool on the global registry.
func OnBeforeTool(name string, priority int, fn ToolHookFn) { global.OnBeforeTool(name, priority, fn) }

// OnAfterTool registers fn for EventPostTool on the global registry.
func OnAfterTool(name string, priority int, fn ToolHookFn) { global.OnAfterTool(name, priority, fn) }

// OnToolFailure registers fn for EventPostToolFailure on the global registry.
func OnToolFailure(name string, priority int, fn ToolHookFn) {
	global.OnToolFailure(name, priority, fn)
}
