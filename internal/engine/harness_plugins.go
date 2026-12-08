package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/harness/document"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// ModelBinding describes the transport selected by the host (or a mounted plugin).
type ModelBinding struct {
	Client            ChatClient
	Provider, Model   string
	DeploymentRouting bool
}

// TurnDriver runs a single user turn. Session.Stream owns the event channel and
// closes it when the driver returns. A native driver runs as trusted host code.
type TurnDriver func(context.Context, *Session, chan<- StreamEvent)

// PromptContext describes the workspace for a new session. During an evaluation
// Workspace is the private trial directory containing its task files.
type PromptContext struct {
	Workspace  string
	Evaluation bool
}

// PromptProvider constructs the base system prompt before the host mounts a session.
type PromptProvider func(context.Context, PromptContext) (string, error)

// ToolsContext identifies the session's workspace when its registry is constructed.
type ToolsContext struct{ Workspace string }

// ToolsProvider creates a replacement tool set for one ordinary agent
// session. The host applies its CLI filter and external-tool permission policy.
type ToolsProvider func(context.Context, ToolsContext) ([]tool.Tool, error)

// ApplicationContext carries the arguments and streams of a profile's default application.
type ApplicationContext struct {
	Args           []string
	Workspace      string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Config         json.RawMessage
}

// ApplicationProvider runs a product surface as the root entry point.
type ApplicationProvider func(context.Context, ApplicationContext) error

// JournalProvider owns session event log construction, restore, and export.
// The live log is also used by permission, goal, and tool audit services.
type JournalProvider interface {
	Restore([]eventlog.WireEvent) (*eventlog.Log, error)
	Export(*eventlog.Log) ([]eventlog.WireEvent, error)
}

// CommandPlugin adds a human-invoked CLI command. Its Run receives the
// selected row configuration, arguments, workspace and standard streams.
type CommandPlugin struct {
	Name        string
	Description string
	Run         ApplicationProvider
}

var commandNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// TitleProvider derives a title from a session's conversation.
type TitleProvider func(context.Context, *Session) (string, error)

// HarnessPlugin supplies exactly one native implementation.
type HarnessPlugin struct {
	Document    document.Provider
	Shell       tool.ShellProvider
	Command     *CommandPlugin
	Title       TitleProvider
	Application ApplicationProvider
	Name        string
	Model       func(ModelBinding) ModelBinding
	Loop        TurnDriver
	Journal     JournalProvider
	Prompt      PromptProvider
	Tools       ToolsProvider
	// Service supplies a named capability declared by a profile row.
	Service services.Factory
	// Requires names the profile rows available to Setup and Service.
	Requires []string
	// Setup acquires resources for the selected implementation before use.
	// Register release functions on the scope as resources are acquired.
	Setup func(context.Context, *services.Scope) error
	// ValidateConfig checks a row's complete config during profile resolution.
	ValidateConfig func(json.RawMessage) error
}

func (p HarnessPlugin) kind() (string, error) {
	var kinds []string
	if p.Document != nil {
		kinds = append(kinds, "document.preview")
	}
	if p.Shell != nil {
		kinds = append(kinds, "shell")
	}
	if p.Command != nil {
		if !commandNamePattern.MatchString(p.Command.Name) || p.Command.Description == "" || p.Command.Run == nil {
			return "", fmt.Errorf("native command provider %q must supply a command name, description and handler", p.Name)
		}
		kinds = append(kinds, "command."+p.Command.Name)
	}
	if p.Title != nil {
		kinds = append(kinds, "title")
	}
	if p.Application != nil {
		kinds = append(kinds, "application")
	}
	if p.Model != nil {
		kinds = append(kinds, "model")
	}
	if p.Loop != nil {
		kinds = append(kinds, "loop")
	}
	if p.Journal != nil {
		kinds = append(kinds, "journal")
	}
	if p.Prompt != nil {
		kinds = append(kinds, "prompt")
	}
	if p.Tools != nil {
		kinds = append(kinds, "tools")
	}
	if p.Service != nil {
		kinds = append(kinds, "service")
	}
	if p.Name == "" || len(kinds) != 1 {
		return "", fmt.Errorf("native harness plugin %q must name exactly one service", p.Name)
	}
	return kinds[0], nil
}

// Provider describes this plugin to the profile resolver.
func (p HarnessPlugin) Provider() (profile.Provider, error) {
	kind, err := p.kind()
	return profile.Provider{Name: p.Name, Kind: kind, Dynamic: kind == "service", Requires: slices.Clone(p.Requires), Validate: p.ValidateConfig}, err
}

type memoryJournal struct{ transient bool }

func (memoryJournal) Restore(wire []eventlog.WireEvent) (*eventlog.Log, error) {
	if len(wire) == 0 {
		return eventlog.New(nil), nil
	}
	return eventlog.Rehydrate(wire, nil)
}

func (j memoryJournal) Export(log *eventlog.Log) ([]eventlog.WireEvent, error) {
	if j.transient || log == nil {
		return nil, nil
	}
	return eventlog.MarshalWire(log.Snapshot())
}

func hostModel(b ModelBinding) ModelBinding { return b }

type harnessServices struct {
	title       TitleProvider
	chatOnly    bool
	customModel bool
	customTools bool
	model       func(ModelBinding) ModelBinding
	driver      TurnDriver
	journal     JournalProvider
}

var defaultHarnessServices = harnessServices{
	model:   hostModel,
	driver:  agentDriver,
	journal: memoryJournal{},
}

func agentDriver(ctx context.Context, s *Session, out chan<- StreamEvent) {
	s.runTurnLoop(ctx, out, true)
}

func chatDriver(ctx context.Context, s *Session, out chan<- StreamEvent) {
	s.runTurnLoop(ctx, out, false)
}

var builtinHarnessPlugins = []HarnessPlugin{
	{Name: "title.journal", Title: func(_ context.Context, s *Session) (string, error) { return s.JournalTitle(), nil }},
	{Name: "title.model", Title: generateTitleWithFallback},
	{Name: "model.relay", Model: hostModel},
	{Name: "model.offline", Model: func(ModelBinding) ModelBinding {
		return ModelBinding{Client: OfflineChatClient(), Provider: "offline", Model: "diagnostic"}
	}},
	{Name: "loop.agent", Loop: agentDriver},
	{Name: "loop.chat", Loop: chatDriver},
	{Name: "journal.memory", Journal: memoryJournal{}},
	{Name: "journal.transient", Journal: memoryJournal{transient: true}},
}

// ChildExecutionProvider resolves one explicitly selected model or turn loop.
func ChildExecutionProvider(kind, name string, extra []HarnessPlugin) (HarnessPlugin, error) {
	for _, plugin := range slices.Concat(builtinHarnessPlugins, extra) {
		if plugin.Name == name {
			actual, err := plugin.kind()
			if err == nil && actual == kind && (kind == "loop" || kind == "model") {
				return plugin, nil
			}
		}
	}
	return HarnessPlugin{}, fmt.Errorf("unknown child %s provider %q", kind, name)
}

func HarnessSlots() []profile.Slot {
	return []profile.Slot{
		{ID: "title", Kind: "title", Plugin: "title.journal"},
		{ID: "model", Kind: "model", Plugin: "model.relay"},
		{ID: "loop", Kind: "loop", Plugin: "loop.agent"},
		{ID: "journal", Kind: "journal", Plugin: "journal.memory"},
	}
}

func HarnessAlternatives() []profile.Provider {
	return []profile.Provider{
		{Name: "title.model", Kind: "title"},
		{Name: "model.offline", Kind: "model"},
		{Name: "loop.chat", Kind: "loop"},
		{Name: "journal.transient", Kind: "journal"},
	}
}

// ApplyHarnessPlan mounts providers on a newly constructed session before its
// first turn. Resolution and journal restoration complete before committing
// the selection. Native providers can be supplied alongside the built-ins.
func ApplyHarnessPlan(s *Session, plan profile.Plan, extra ...HarnessPlugin) error {
	if s == nil || s.llm == nil || s.persist == nil {
		return fmt.Errorf("harness: initialized session required")
	}
	providers := make(map[string]HarnessPlugin, len(builtinHarnessPlugins)+len(extra))
	for _, p := range slices.Concat(builtinHarnessPlugins, extra) {
		if _, err := p.kind(); err != nil {
			return err
		}
		if _, found := providers[p.Name]; found {
			return fmt.Errorf("duplicate native harness plugin %q", p.Name)
		}
		providers[p.Name] = p
	}
	var mounted harnessServices
	toolsName := plan.Choice("tools")
	mounted.customTools = toolsName != "" && toolsName != "tools.standard"
	for _, slot := range HarnessSlots() {
		name := plan.Choice(slot.ID)
		if name == "" {
			name = slot.Plugin
		}
		p, ok := providers[name]
		kind, _ := p.kind()
		if !ok || kind != slot.Kind {
			return fmt.Errorf("harness: no native %s provider %q", slot.ID, name)
		}
		switch kind {
		case "title":
			mounted.title = p.Title
		case "model":
			mounted.model = p.Model
			mounted.customModel = name != "model.relay"
		case "loop":
			mounted.driver = p.Loop
			mounted.chatOnly = name == "loop.chat"
		case "journal":
			mounted.journal = p.Journal
		}
	}

	if err := s.mountHarness(mounted); err != nil {
		return err
	}
	s.syncCascadeDefaultModel()
	s.refreshContextWindowCache()
	return nil
}

func (s *Session) mountHarness(mounted harnessServices) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.harnessStarted {
		return fmt.Errorf("harness: profile must be mounted before the first turn")
	}
	binding := mounted.model(s.hostModel)
	if binding.Client == nil {
		return fmt.Errorf("harness: model plugin returned an empty transport")
	}
	old := s.persist.Journal()
	var wire []eventlog.WireEvent
	var err error
	if old != nil {
		wire, err = eventlog.MarshalWire(old.Snapshot())
		if err != nil {
			return err
		}
	}
	log, err := mounted.journal.Restore(wire)
	if err != nil {
		return fmt.Errorf("harness: mount journal: %w", err)
	}
	if log == nil {
		return fmt.Errorf("harness: journal provider returned an empty log")
	}
	s.harness = mounted
	s.harnessErr = nil
	s.attachJournal(log)
	s.llm.bind(binding)
	s.Cost.SetModel(binding.Model)
	return nil
}

func (s *Session) attachJournal(log *eventlog.Log) {
	s.persist.SetJournal(log)
	s.taskBoard = nil
	if s.perms != nil {
		s.perms.SetJournal(log)
	}
	if s.life != nil && s.life.Pipeline() != nil {
		s.life.Pipeline().SetJournal(log)
	}
	if s.goals != nil {
		s.goals.SetJournal(log)
	}
	if s.scheduleManager != nil {
		s.attachSchedule(log)
	}
}

// OfflineChatClient reports the shape of a model request without performing
// inference, invoking tools or opening a connection.
func OfflineChatClient() ChatClient { return offlineModel{} }

type offlineModel struct{}

func (offlineModel) ManagesResilience() bool { return true }
func (offlineModel) Chat(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &types.RelayResponse{
		Content:      fmt.Sprintf("Reflect offline diagnostic. The session supplied %d messages and %d tools. Select an inference model plugin for a generated answer.", len(messages), len(opts.Tools)),
		FinishReason: "end_turn", Usage: &types.RelayUsage{},
	}, nil
}

func (client offlineModel) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	resp, err := client.Chat(ctx, messages, opts)
	if err != nil {
		return nil, err
	}
	events := make(chan types.RelayStreamEvent, 2)
	events <- types.RelayStreamEvent{Type: "content", Content: resp.Content}
	events <- types.RelayStreamEvent{Type: "done", StopReason: resp.FinishReason, Usage: resp.Usage}
	close(events)
	return &types.StreamResult{Events: events}, nil
}
