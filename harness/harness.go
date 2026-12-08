// Package harness exposes Reflect's service runtime and the native model,
// turn-loop, tool, prompt and journal contracts. Register trusted plugins with
// Run and select implementations in a harness profile.
package harness

import (
	"context"

	"github.com/GrayCodeAI/reflect/cmd"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/harness/document"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// Plugin supplies one implementation and may require services by slot ID. Model factories receive the
// host's transport selection. Turn drivers own one user turn. Journal providers
// construct the live audit log and control its serialized representation. Prompt
// providers receive the session workspace and return a base system prompt.
type Plugin = engine.HarnessPlugin

type TitleProvider = engine.TitleProvider

// DocumentProvider supplies previews of files selected in the browser.
type (
	DocumentProvider = document.Provider
	DocumentView     = document.View
	DocumentSection  = document.Section
)

type Command = engine.CommandPlugin

type ShellProvider = tool.ShellProvider

// A ServiceFactory exports one value from a mounted row. Its scope provides
// that row's configuration, dependency lookup and cleanup registration.
type (
	ServiceScope   = services.Scope
	ServiceFactory = services.Factory
	ServiceSpec    = services.Spec
	ServiceRuntime = services.Runtime
)

// LookupService retrieves a dependency by row ID and checks its Go type.
func LookupService[T any](scope *ServiceScope, id string) (T, bool) {
	if scope != nil {
		if value, ok := scope.Lookup(id); ok {
			dependency, matches := value.(T)
			return dependency, matches
		}
	}
	var zero T
	return zero, false
}

// MountServices starts a standalone graph. Call Close to release its effects.
func MountServices(ctx context.Context, specs ...ServiceSpec) (*ServiceRuntime, error) {
	return services.Mount(ctx, specs)
}

type (
	ModelBinding        = engine.ModelBinding
	ChatClient          = engine.ChatClient
	TurnDriver          = engine.TurnDriver
	Session             = engine.Session
	StreamEvent         = engine.StreamEvent
	StreamUsage         = engine.StreamUsage
	PromptProvider      = engine.PromptProvider
	PromptContext       = engine.PromptContext
	ApplicationContext  = engine.ApplicationContext
	ApplicationProvider = engine.ApplicationProvider
)

// Tool is an executable implementation. Optional Aliases() []string supplies
// alternate wire names that follow the same authorization and CLI filters.
type (
	Tool          = tool.Tool
	ToolSchema    = tool.ToolSchema
	ToolProperty  = tool.SchemaProperty
	ToolsProvider = engine.ToolsProvider
	ToolsContext  = engine.ToolsContext
)

// These are the model transport's request, response, and stream types.
type (
	Message            = types.RelayMessage
	ChatOptions        = types.ChatOptions
	Response           = types.RelayResponse
	Usage              = types.RelayUsage
	ModelTool          = types.RelayTool
	ToolCall           = types.ToolCall
	ToolResult         = types.ToolResult
	ModelEvent         = types.RelayStreamEvent
	ContinuationConfig = types.ContinuationConfig
	StreamResult       = types.StreamResult
)

type (
	JournalProvider = engine.JournalProvider
	Journal         = eventlog.Log
	JournalEvent    = eventlog.Event
	JournalListener = eventlog.Listener
	WireEvent       = eventlog.WireEvent
)

// RestoreJournal restores a new event log, optionally observing subsequent
// live appends. Passing an empty wire slice creates a fresh journal.
func RestoreJournal(wire []WireEvent, listener JournalListener) (*Journal, error) {
	return eventlog.Rehydrate(wire, listener)
}

// ExportJournal captures the log in Reflect's durable session format.
func ExportJournal(log *Journal) ([]WireEvent, error) {
	return eventlog.MarshalWire(log.Snapshot())
}

// Run executes Reflect using the process's command-line arguments. Every call
// closes the selected plugin scopes and runs their registered cleanup functions
// when the CLI returns.
func Run(plugins ...Plugin) error {
	return cmd.ExecuteWithHarnessPlugins(plugins...)
}
