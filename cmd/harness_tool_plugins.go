package cmd

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/lsp"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// A native tool contributes its own name, schema, aliases and execution policy.
// start is used only for tools that acquire runtime resources on activation.
type nativeToolPlugin struct {
	localPTY  bool
	tool      tool.Tool
	eager     bool
	available func() bool
	start     func(string) tool.Tool
}

func currentCredentialGate() tool.CredentialGateFn {
	gate, _ := credentialGate.Load().(tool.CredentialGateFn)
	return gate
}

func nativeToolPlugins() []nativeToolPlugin {
	return []nativeToolPlugin{
		{tool: tool.BashTool{}, eager: true},
		{tool: tool.FileReadTool{}, eager: true},
		{tool: tool.FileWriteTool{}, eager: true},
		{tool: tool.FileEditTool{}, eager: true},
		{tool: tool.StructuredEditTool{}, eager: true},
		{tool: tool.LSTool{}, eager: true},
		{tool: tool.GlobTool{}, eager: true},
		{tool: tool.GrepTool{}, eager: true},
		{tool: tool.WebFetchTool{}, eager: true},
		{tool: tool.WebSearchTool{}, eager: true},
		{tool: tool.ToolSearchTool{}, eager: true},
		{tool: tool.SkillTool{}, eager: true},
		{tool: tool.MemoryTool{}, eager: true, available: func() bool { return tool.MemoryTool{}.EnabledForCatalog() }},
		{tool: tool.SessionQueryTool{}, eager: true},
		{tool: tool.ScheduleCreateTool{}, eager: true},
		{tool: tool.ScheduleListTool{}, eager: true},
		{tool: tool.ScheduleDeleteTool{}, eager: true},
		{tool: tool.TerminalCreateTool{}, eager: true, localPTY: true},
		{tool: tool.TerminalSendTool{}, eager: true, localPTY: true},
		{tool: tool.TerminalReadTool{}, eager: true, localPTY: true},
		{tool: tool.TerminalListTool{}, eager: true, localPTY: true},
		{tool: tool.TerminalResizeTool{}, eager: true, localPTY: true},
		{tool: tool.TerminalKillTool{}, eager: true, localPTY: true},
		{tool: tool.AgentTool{}, eager: true},
		{tool: tool.MultiAgentTool{}, eager: true},
		{tool: tool.AskUserQuestionTool{}, eager: true},
		{tool: tool.TodoWriteTool{}, eager: true},
		{tool: tool.TaskOutputTool{}, eager: true},
		{tool: tool.TaskStopTool{}, eager: true},
		{tool: tool.WaitTasksTool{}, eager: true},
		{tool: tool.KillTaskTool{}, eager: true},
		{tool: tool.MonitorTool{}, eager: true},
		{tool: tool.MultiEditTool{}, eager: true},
		{tool: tool.BrowserTool{}, eager: true},
		{tool: tool.ScreenshotTool{}, eager: true},
		{tool: tool.ToolHealthTool{}, eager: true},
		{tool: tool.RequestCredentialTool{Gateway: currentCredentialGate}, eager: true},
		{tool: tool.PowerShellTool{}, eager: true, available: tool.IsPowerShellAvailable},
		{tool: tool.LSPTool{}, eager: true, start: func(cwd string) tool.Tool {
			// Shared per-cwd manager: registries are built per session
			// (per daemon request), but the manager (reaper goroutine +
			// language-server clients) is built once per cwd.
			return tool.LSPTool{Manager: lsp.SharedManagerFromProject(cwd)}
		}},
		{tool: tool.GitTool{}},
		{tool: tool.OutlineTool{}},
		{tool: &tool.SmartReaderTool{}},
		{tool: tool.PatchTool{}},
		{tool: tool.StrReplaceEditorTool{}},
		{tool: tool.PresentTool{}},
		{tool: tool.TimelineTool{}},
		{tool: tool.RalphTool{}},
		{tool: tool.SessionListTool{}},
		{tool: tool.SessionControlTool{}},
		{tool: tool.ForgeTool{}},
		{tool: tool.BatchTool{}},
		{tool: tool.TransactionTool{}},
		{tool: &tool.AutoImportTool{}, start: func(string) tool.Tool { return tool.NewAutoImportTool() }},
		{tool: tool.ImportOrganizerTool{}},
		{tool: &tool.RefactorTool{}, start: func(cwd string) tool.Tool {
			// Wire the shared per-cwd manager so rename_symbol resolves
			// through the language server instead of always taking the
			// regex fallback (the fallback still runs when the manager
			// errors or has no server for the file's language).
			rt := tool.NewRefactorTool()
			rt.Manager = lsp.SharedManagerFromProject(cwd)
			return rt
		}},
		{tool: tool.ConflictResolverTool{}},
		// Not offered: a debugger session doesn't outlive the call that starts
		// it, so stepping, continuing and breakpoints can't work.
		{tool: tool.DebuggerTool{}, available: func() bool { return false }},
		{tool: tool.ProjectVerifyTool{}},
		{tool: tool.AppVerifyTool{}},
		// P0-3 honesty: GenerateMedia/CodeMatch are hidden from
		// the default catalog while their backend is unavailable (same
		// `available` gate PowerShell uses). They reappear automatically
		// when a host wires a backend / a cgo build links tree-sitter;
		// direct Execute still fails closed with the prerequisite named.
		{tool: tool.GenerateMediaTool{}, available: tool.MediaBackendAvailable},
		{tool: tool.DependencyAuditTool{}},
		{tool: tool.GitHubTool{}},
		{tool: &tool.PRGeneratorTool{}},
		{tool: tool.ProposalTool{}},
		{tool: tool.DesignTool{}},
		{tool: tool.SpecInterviewTool{}},
		{tool: tool.SpecMockupTool{}},
		{tool: tool.SpecifyTool{}},
		{tool: tool.PlanTool{}},
		{tool: tool.TasksTool{}},
		{tool: tool.ApproveImplementationTool{}},
		{tool: tool.SpecAdvancePhaseTool{}},
		{tool: tool.SpecRestartTool{}},
		{tool: tool.SpecStatusTool{}},
		{tool: tool.SpecEditTool{}},
		{tool: tool.SpecListTool{}},
		{tool: tool.SpecResetTool{}},
		{tool: tool.SpecConfigTool{}},
		{tool: tool.ClarifyTool{}},
		{tool: tool.SpecAdaptiveTool{}},
		{tool: tool.SpecAdrTool{}},
		{tool: tool.AnalyzeTool{}},
		{tool: tool.SpecBddTool{}},
		{tool: tool.SpecBlastTool{}},
		{tool: tool.ChecklistTool{}},
		{tool: tool.ConstitutionTool{}},
		{tool: tool.ConvergeTool{}},
		{tool: tool.SpecDriftTool{}},
		{tool: tool.SpecGroundTool{}},
		{tool: tool.SpecLinksTool{}},
		{tool: tool.SpecMasterTool{}},
		{tool: tool.SpecParallelTool{}},
		{tool: tool.SpecPlanVariationsTool{}},
		{tool: tool.SpecProgressTool{}},
		{tool: tool.SpecPropertiesTool{}},
		{tool: tool.SpecProvenanceTool{}},
		{tool: tool.SpecReviewTool{}},
		{tool: tool.SpecScaleTool{}},
		{tool: tool.SpecSuperTool{}},
		{tool: tool.SpecTestFirstTool{}},
		{tool: tool.SpecTestGenTool{}},
		{tool: tool.SpecTraceTool{}},
		{tool: tool.SpecVersionTool{}},
		{tool: tool.TasksToIssuesTool{}},
		{tool: tool.NotebookEditTool{}},
		{tool: tool.EnterWorktreeTool{}},
		{tool: tool.ExitWorktreeTool{}},
		{tool: tool.ListMcpResourcesTool{}},
		{tool: tool.ReadMcpResourceTool{}},
		{tool: tool.ConfigTool{}},
		{tool: tool.BriefTool{}},
		{tool: tool.TaskCreateTool{}},
		{tool: tool.TaskGetTool{}},
		{tool: tool.TaskListTool{}},
		{tool: tool.TaskUpdateTool{}},
		{tool: tool.TaskRunTool{}},
		{tool: tool.SleepTool{}},
		{tool: tool.CronCreateTool{}},
		{tool: tool.CronDeleteTool{}},
		{tool: tool.CronListTool{}},
		{tool: tool.VerifyPlanExecutionTool{}},
		{tool: tool.WorkflowTool{}},
		{tool: tool.McpAuthTool{}},
		{tool: tool.DiagnosticsTool{}},
		{tool: tool.CodeSearchTool{}},
		{tool: tool.CodeMatchTool{}, available: tool.CodeMatchAvailable},
		{tool: tool.FuzzyFindTool{}},
		{tool: tool.BatchExecTool{}},
		{tool: tool.SearchXTool{}},
		{tool: tool.ToolsetTool{}},
		{tool: tool.DownloadTool{}},
		{tool: tool.AgenticFetchTool{}},
		{tool: tool.ImpactTool{}},
		{tool: tool.GitHistoryTool{}},
		{tool: tool.CodeGraphTool{}},
		{tool: tool.NilAwayTool{}},
		{tool: tool.ReviveTool{}},
		// MCPLSP delegates to the LSPTool backend (same manager wiring as
		// LSPTool above); like LSPTool it is ungated — execution really
		// happens (language server, else codegraph/linter fallbacks), and
		// hover fails closed with the missing backend named.
		{tool: tool.MCPLanguageServerTool{}, start: func(cwd string) tool.Tool {
			return tool.MCPLanguageServerTool{Manager: lsp.SharedManagerFromProject(cwd)}
		}},
		{tool: tool.SQLTool{}},
		{tool: tool.JobsTool{}},
	}
}

func (p nativeToolPlugin) slotID() string { return "tool." + p.tool.Name() }

func (p nativeToolPlugin) enabled(plan profile.Plan) bool {
	return (!p.localPTY || localPTYShell(plan)) && plan.Choice("tools") == "tools.standard" && plan.Enabled(p.slotID()) &&
		(p.available == nil || p.available())
}

func toolPluginSlots() []profile.Slot {
	slots := []profile.Slot{
		{ID: "tools", Kind: "tools", Plugin: "tools.standard"},
		{ID: "tools.host", Kind: "tools.host", Plugin: "builtin.host", Optional: true},
		{ID: "tools.mcp", Kind: "tools.mcp", Plugin: "builtin.mcp", Optional: true},
		{ID: "tools.installed", Kind: "tools.installed", Plugin: "builtin.installed", Optional: true},
	}
	for _, p := range nativeToolPlugins() {
		id := p.slotID()
		slots = append(slots, profile.Slot{ID: id, Kind: id, Plugin: "builtin." + p.tool.Name(), Optional: true})
	}
	return slots
}

func toolPluginAlternatives() []profile.Provider {
	return []profile.Provider{{Kind: "tools", Name: "tools.empty"}}
}

// selectedNativeTools enumerates native descriptors without starting resources
// such as LSP managers. Each registry gets its own instances when activated.
func selectedNativeTools(plan profile.Plan) (eager, lazy []tool.Tool) {
	for _, p := range nativeToolPlugins() {
		if !p.enabled(plan) {
			continue
		}
		if p.eager {
			eager = append(eager, p.tool)
		} else {
			lazy = append(lazy, p.tool)
		}
	}
	if plan.Choice("tools") == "tools.standard" && plan.Choice("program") == "program.wasm" {
		if program, err := programTool(plan.Config("program")); err == nil {
			eager = append(eager, program)
		}
	}
	return eager, lazy
}

// allTools is the unconditional inventory used for built-in capability policy checks.
func allTools() []tool.Tool {
	plugins := nativeToolPlugins()
	out := make([]tool.Tool, 0, len(plugins))
	for _, p := range plugins {
		out = append(out, p.tool)
	}
	return out
}

func programTool(raw json.RawMessage) (tool.RunCodeTool, error) {
	var cfg struct {
		Tools    []string `json:"tools"`
		MaxCalls *int     `json:"max_calls"`
	}
	if err := profile.Decode(raw, &cfg); err != nil {
		return tool.RunCodeTool{}, err
	}
	if len(cfg.Tools) == 0 || len(cfg.Tools) > 128 {
		return tool.RunCodeTool{}, fmt.Errorf("a program must bind 1 to 128 tool names")
	}
	seen := make(map[string]bool)
	for _, name := range cfg.Tools {
		if name == "" || name != strings.TrimSpace(name) || strings.EqualFold(name, "RunCode") || seen[name] {
			return tool.RunCodeTool{}, fmt.Errorf("invalid or duplicate program tool %q", name)
		}
		seen[name] = true
	}
	maxCalls := 32
	if cfg.MaxCalls != nil {
		maxCalls = *cfg.MaxCalls
	}
	if maxCalls < 1 || maxCalls > 128 {
		return tool.RunCodeTool{}, fmt.Errorf("program max_calls must be in [1, 128]")
	}
	return tool.RunCodeTool{Tools: cfg.Tools, MaxCalls: maxCalls}, nil
}

// Native terminal tools only implement host PTYs. A command backend cannot
// substitute a remote, WASM, or sandbox shell for a local interactive process.
func localPTYShell(plan profile.Plan) bool {
	shell := plan.Choice("shell")
	return shell == "" || shell == "shell.settings"
}
