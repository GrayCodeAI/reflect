package hooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// EventType represents a hook event.
type EventType string

const (
	EventPreQuery         EventType = "pre_query"
	EventPostQuery        EventType = "post_query"
	EventPreTool          EventType = "pre_tool"
	EventPostTool         EventType = "post_tool"
	EventPreCompact       EventType = "pre_compact"
	EventPostCompact      EventType = "post_compact"
	EventFileChanged      EventType = "file_changed"
	EventSessionStart     EventType = "session_start"
	EventSessionEnd       EventType = "session_end"
	EventPermissionAsk    EventType = "permission_ask"
	EventError            EventType = "error"
	EventTestResult       EventType = "test_result"
	EventUserPromptQueued EventType = "user_prompt_queued"
	EventTurnStarted      EventType = "turn_started"
	EventPostToolFailure  EventType = "post_tool_failure"
	EventPermissionResult EventType = "permission_result"
	EventSessionHeartbeat EventType = "session_heartbeat"
	EventSubagentTask     EventType = "task_started"
	EventStopFailure      EventType = "stop_failure"
	EventInterrupt        EventType = "interrupt"
	EventNotification     EventType = "notification"
)

// EventEnvelope provides structured, typed metadata for hook events.
// It wraps the raw payload with tracing and context fields.
type EventEnvelope struct {
	Timestamp     time.Time              `json:"timestamp"`
	Source        string                 `json:"source"`         // e.g. "hooks", "mission", "plugin"
	SessionID     string                 `json:"session_id"`     // session that triggered the event
	AgentID       string                 `json:"agent_id"`       // agent that triggered the event
	CorrelationID string                 `json:"correlation_id"` // traces across hook chains
	EventType     EventType              `json:"event_type"`
	Payload       map[string]interface{} `json:"payload"` // event-specific data
}

// EnvelopeFn is the typed hook function signature using EventEnvelope.
type EnvelopeFn func(ctx context.Context, envelope EventEnvelope) error

// Hook is a registered hook function.
type Hook struct {
	Name     string
	Event    EventType
	Priority int                                                          // lower = earlier
	Fn       func(ctx context.Context, data map[string]interface{}) error // legacy
	FnV2     EnvelopeFn                                                   // typed envelope (preferred)
}

// Registry stores and executes hooks.
type Registry struct {
	mu    sync.RWMutex
	hooks map[EventType][]Hook
	// asyncWG tracks fire-and-forget hooks so owners can drain them during
	// shutdown or deterministic tests.
	asyncWG sync.WaitGroup
}

// NewRegistry creates a new hook registry.
func NewRegistry() *Registry {
	return &Registry{
		hooks: make(map[EventType][]Hook),
	}
}

// Register adds a hook to the registry.
func (r *Registry) Register(h Hook) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks[h.Event] = append(r.hooks[h.Event], h)
	// Sort by priority
	sortHooks(r.hooks[h.Event])
}

// Unregister removes every hook with the given name from the registry.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for event, hs := range r.hooks {
		kept := hs[:0]
		for _, h := range hs {
			if h.Name != name {
				kept = append(kept, h)
			}
		}
		r.hooks[event] = kept
	}
}

// Execute runs all hooks for an event.
// Fail-open: hook errors are logged but do not stop execution of subsequent hooks.
func (r *Registry) Execute(ctx context.Context, event EventType, data map[string]interface{}) error {
	env := EventEnvelope{
		Timestamp: time.Now(),
		Source:    "hooks",
		EventType: event,
		Payload:   data,
	}
	return r.ExecuteEnvelope(ctx, env)
}

// ExecuteEnvelope runs all hooks for an event using a typed EventEnvelope.
// Hooks with FnV2 set receive the envelope directly; legacy Fn hooks receive the payload.
// Fail-open: hook errors are logged but do not stop execution of subsequent hooks.
func (r *Registry) ExecuteEnvelope(ctx context.Context, env EventEnvelope) error {
	r.mu.RLock()
	handlers := slices.Clone(r.hooks[env.EventType])
	r.mu.RUnlock()

	if ctx != nil {
		if extra, _ := ctx.Value(additionalKey{}).([]Hook); len(extra) > 0 {
			for _, h := range extra {
				if h.Event == env.EventType {
					handlers = append(handlers, h)
				}
			}
			sortHooks(handlers)
		}
	}
	var firstErr error
	for _, h := range handlers {
		var err error
		if h.FnV2 != nil {
			err = h.FnV2(ctx, env)
		} else if h.Fn != nil {
			err = h.Fn(ctx, env.Payload)
		}
		if err != nil {
			// Log the error but continue executing remaining hooks (fail-open)
			fmt.Fprintf(os.Stderr, "WARNING: hook %q failed (continuing): %v\n", h.Name, err)
			if firstErr == nil {
				firstErr = fmt.Errorf("hook %s failed: %w", h.Name, err)
			}
		}
	}
	return firstErr
}

// ExecuteAsync runs hooks asynchronously and records them for WaitAsync.
// The caller's values and trace span are preserved, but cancellation is
// detached so a normal request teardown does not kill post-event observers.
func (r *Registry) ExecuteAsync(ctx context.Context, event EventType, data map[string]interface{}) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	r.asyncWG.Add(1)
	go func() {
		defer r.asyncWG.Done()
		if err := r.Execute(ctx, event, data); err != nil {
			slog.Warn("async hook execution failed", "event", event, "error", err)
		}
	}()
}

// ExecuteAsyncEnvelope runs hooks asynchronously using a typed EventEnvelope.
func (r *Registry) ExecuteAsyncEnvelope(ctx context.Context, env EventEnvelope) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	r.asyncWG.Add(1)
	go func() {
		defer r.asyncWG.Done()
		if err := r.ExecuteEnvelope(ctx, env); err != nil {
			slog.Warn("async hook execution failed", "event", env.EventType, "error", err)
		}
	}()
}

// WaitAsync waits for currently queued asynchronous hooks to finish or for
// ctx to expire. Callers must stop scheduling new async hooks before waiting.
//
// The internal goroutine may outlive WaitAsync if the context expires first;
// it will terminate once all tracked hooks complete (the goroutine is not
// leaked indefinitely — it drains when the last hook's Done() is called).
func (r *Registry) WaitAsync(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	done := make(chan struct{})
	go func() {
		r.asyncWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func sortHooks(hooks []Hook) {
	for i := 0; i < len(hooks); i++ {
		for j := i + 1; j < len(hooks); j++ {
			if hooks[j].Priority < hooks[i].Priority {
				hooks[i], hooks[j] = hooks[j], hooks[i]
			}
		}
	}
}

// Global registry instance.
var global = NewRegistry()

type registryKey struct{}

// WithRegistry scopes lifecycle hook dispatch and draining to this context.
// Tool permission decisions continue to use the process policy.
func WithRegistry(ctx context.Context, registry *Registry) context.Context {
	return context.WithValue(ctx, registryKey{}, registry)
}

func registryFor(ctx context.Context) *Registry {
	if ctx != nil {
		if registry, ok := ctx.Value(registryKey{}).(*Registry); ok && registry != nil {
			return registry
		}
	}
	return global
}

// Register adds a hook to the global registry.
func Register(h Hook) { global.Register(h) }

// Unregister removes hooks with the given name from the global registry.
func Unregister(name string) { global.Unregister(name) }

// Execute runs all hooks for an event on the context registry, defaulting to the global registry.
func Execute(ctx context.Context, event EventType, data map[string]interface{}) error {
	return registryFor(ctx).Execute(ctx, event, data)
}

// ExecuteAsync runs hooks asynchronously on the context registry.
func ExecuteAsync(ctx context.Context, event EventType, data map[string]interface{}) {
	registryFor(ctx).ExecuteAsync(ctx, event, data)
}

// ExecuteEnvelope runs all hooks for an event on the context registry using a typed envelope.
func ExecuteEnvelope(ctx context.Context, env EventEnvelope) error {
	return registryFor(ctx).ExecuteEnvelope(ctx, env)
}

// ExecuteAsyncEnvelope runs hooks asynchronously on the context registry using a typed envelope.
func ExecuteAsyncEnvelope(ctx context.Context, env EventEnvelope) {
	registryFor(ctx).ExecuteAsyncEnvelope(ctx, env)
}

// WaitAsync waits for queued asynchronous hooks on the context registry.
func WaitAsync(ctx context.Context) error { return registryFor(ctx).WaitAsync(ctx) }

// AdaptLegacyFn wraps a legacy hook function into an EnvelopeFn.
// The legacy function receives only the payload from the envelope.
func AdaptLegacyFn(fn func(ctx context.Context, data map[string]interface{}) error) EnvelopeFn {
	return func(ctx context.Context, env EventEnvelope) error {
		return fn(ctx, env.Payload)
	}
}

// CommandHook defines a hook that runs a shell command when triggered.
type CommandHook struct {
	Name    string `yaml:"name"`
	Event   string `yaml:"event"`
	Pattern string `yaml:"pattern,omitempty"`
	Command string `yaml:"command"`
	Timeout int    `yaml:"timeout,omitempty"`
	Async   bool   `yaml:"async,omitempty"`
}

// loadHooksDir returns the command hooks of the .md files in dir. Their commands
// run in workDir. The folder of a project needs folder trust.
func loadHooksDir(dir, workDir string) ([]Hook, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := trust.AllowLoadPath(dir); err != nil {
		return nil, err
	}
	var loaded []Hook
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("failed to read hook", "path", path, "error", err)
			continue
		}
		h, err := ParseCommandHook(path, data, workDir)
		if err != nil {
			slog.Warn("failed to parse hook", "path", path, "error", err)
			continue
		}
		if h == nil {
			continue
		}
		// Extension consent: the directory already passed folder trust
		// (project scope) or is user config, so a first-seen hook
		// baselines; a hook whose command/event/pattern changed since
		// approval is withheld until consent is renewed (trust add or
		// REFLECT_EXTENSION_CONSENT=allow-new).
		if caps, ok := FileCapabilities(data); ok {
			if err := extensionconsent.Open("").Ensure(context.Background(), ConsentIDForFile(path), caps, extensionconsent.Policy{BaselineNew: true}); err != nil {
				slog.Warn("hook withheld pending extension consent", "path", path, "error", err)
				continue
			}
		}
		loaded = append(loaded, *h)
	}
	return loaded, nil
}

// ParseCommandHook parses a Markdown hook without registering or executing it.
// dir is the working directory supplied by the owner of the hook.
func ParseCommandHook(path string, data []byte, dir string) (*Hook, error) {
	content := string(data)
	front, _ := splitFrontmatter(content)
	if front == "" {
		return nil, nil
	}
	var ch CommandHook
	if err := yamlUnmarshal([]byte(front), &ch); err != nil {
		return nil, err
	}
	if ch.Name == "" {
		ch.Name = strings.TrimSuffix(filepath.Base(path), ".md")
	}
	if ch.Event == "" || ch.Command == "" {
		return nil, nil
	}
	h := Hook{
		Name:     ch.Name,
		Event:    EventType(CanonicalEvent(ch.Event)),
		Priority: 50,
		Fn: func(ctx context.Context, data map[string]interface{}) error {
			if path, _ := data["path"].(string); ch.Pattern != "" && !matchPattern(ch.Pattern, path) {
				return nil
			}
			if ch.Async {
				payload := maps.Clone(data)
				RunAsync(ctx, func(ctx context.Context) { _ = executeHookCommand(ctx, &ch, dir, payload) })
				return nil
			}
			return executeHookCommand(ctx, &ch, dir, data)
		},
	}
	return &h, nil
}

func executeHookCommand(ctx context.Context, ch *CommandHook, dir string, data map[string]interface{}) error {
	// Split first: a path with a space is one argument.
	parts := strings.Fields(ch.Command)
	for i, part := range parts {
		parts[i] = os.Expand(part, func(key string) string {
			if s, ok := data[key].(string); ok {
				return s
			}
			return os.Getenv(key)
		})
	}
	timeout := time.Duration(ch.Timeout) * time.Second
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if len(parts) == 0 {
		return fmt.Errorf("empty command for hook %q", ch.Name)
	}
	return runCommand(ctx, dir, parts[0], parts[1:])
}

func matchPattern(pattern, path string) bool {
	matched, err := filepath.Match(pattern, filepath.Base(path))
	if err == nil && matched {
		return true
	}
	matched, err = filepath.Match(pattern, path)
	return err == nil && matched
}

// BuiltinHooks returns the default set of built-in hooks.
func BuiltinHooks() []Hook {
	return []Hook{
		{
			Name:     "session_logger",
			Event:    EventSessionStart,
			Priority: 1,
			Fn: func(ctx context.Context, data map[string]interface{}) error {
				sid, _ := data["session_id"].(string)
				if sid == "" {
					sid = "unknown"
				}
				fmt.Fprintf(os.Stderr, "[hook] session start: %s\n", sid)
				return nil
			},
		},
		{
			Name:     "permission_logger",
			Event:    EventPermissionAsk,
			Priority: 1,
			Fn: func(ctx context.Context, data map[string]interface{}) error {
				tool, _ := data["tool"].(string)
				fmt.Fprintf(os.Stderr, "[hook] permission ask: %s\n", tool)
				return nil
			},
		},
	}
}

func splitFrontmatter(content string) (front, body string) {
	if !strings.HasPrefix(content, "---") {
		return "", content
	}
	rest := content[3:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", content
	}
	return strings.TrimSpace(rest[:idx]), strings.TrimSpace(rest[idx+4:])
}

func yamlUnmarshal(data []byte, v interface{}) error {
	return yaml.Unmarshal(data, v)
}

func runCommand(ctx context.Context, dir, name string, args []string) error {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- hook commands are explicitly configured by the host and executed as argv
	cmd.Dir = dir
	// Extension subprocess: allowlisted env only — parent provider keys
	// and REFLECT_* control vars never leak into hook commands.
	cmd.Env = reflectenv.ExtensionEnv()
	// Not to our own output: that is the screen, or the protocol of a client.
	// A program that the hook leaves running may hold on to it.
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	text := strings.TrimSpace(output.String())
	slog.Debug("hook ran", "command", name, "output", text, "error", err)
	if err != nil && text != "" {
		return fmt.Errorf("%w: %s", err, text)
	}
	return err
}

// ConsentIDForFile returns the extension-consent ID for a hook file.
func ConsentIDForFile(path string) string {
	clean, err := filepath.Abs(path)
	if err != nil {
		clean = filepath.Clean(path)
	}
	return "hook:" + clean
}

// FileCapabilities returns the consent capability set of a hook file's
// frontmatter (name/event/command/pattern/async/timeout). ok is false when
// the file declares no command hook.
func FileCapabilities(data []byte) (caps []string, ok bool) {
	front, _ := splitFrontmatter(string(data))
	if front == "" {
		return nil, false
	}
	var ch CommandHook
	if err := yamlUnmarshal([]byte(front), &ch); err != nil {
		return nil, false
	}
	if ch.Event == "" || ch.Command == "" {
		return nil, false
	}
	return []string{fmt.Sprintf("hook:event=%s|command=%s|pattern=%s|async=%v|timeout=%d",
		CanonicalEvent(ch.Event), ch.Command, ch.Pattern, ch.Async, ch.Timeout)}, true
}

type additionalKey struct{}

// WithAdditionalHooks attaches session-owned observers without replacing the
// registry selected by the host. All handlers share its async-drain lifecycle.
func WithAdditionalHooks(ctx context.Context, handlers []Hook) context.Context {
	return context.WithValue(ctx, additionalKey{}, slices.Clone(handlers))
}
