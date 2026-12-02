// Package harness exposes Reflect's native model, turn-loop, tool, prompt and journal
// contracts to custom CLI launchers. Plugins run as trusted Go code. Register
// each implementation in Run and select it by name in a harness profile.
package harness

import (
	"github.com/GrayCodeAI/reflect/cmd"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// Plugin supplies exactly one implementation. Model factories receive the
// host's transport selection. Turn drivers own one user turn. Journal providers
// construct the live audit log and control its serialized representation. Prompt
// providers receive the session workspace and return a base system prompt.
type Plugin = engine.HarnessPlugin

type (
	ModelBinding   = engine.ModelBinding
	ChatClient     = engine.ChatClient
	TurnDriver     = engine.TurnDriver
	Session        = engine.Session
	StreamEvent    = engine.StreamEvent
	StreamUsage    = engine.StreamUsage
	PromptProvider = engine.PromptProvider
	PromptContext  = engine.PromptContext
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
// releases its plugin registrations when the CLI returns. The launcher owns
// resources supplied by its plugins and can close them after Run.
func Run(plugins ...Plugin) error {
	return cmd.ExecuteWithHarnessPlugins(plugins...)
}
