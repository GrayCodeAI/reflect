package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	sessionfeature "github.com/GrayCodeAI/reflect/internal/features/session"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/spec"
)

// specSubcommand implements the /spec slash command: starts (or reports
// the status of) the independent spec-driven workflow, which gates
// Write/Edit/Bash until a spec/plan/tasks are written and the user
// approves moving to implementation. Independent of the /autonomy trust
// tier — works at any tier, including Autonomous.
type specSubcommand struct{}

func (s *specSubcommand) Name() string      { return "spec" }
func (s *specSubcommand) Aliases() []string { return nil }
func (s *specSubcommand) Description() string {
	return "advanced: opt into the full specification and implementation-approval workflow"
}

func (s *specSubcommand) Usage() string {
	return "/spec [what to build] | /spec status | /spec mockup [open [file]|list|verify [file]|stop] | /spec phases | /spec next | /spec run [--verify \"<cmd>\"] [--max N] [--parallel] [--sandbox auto|os] | /spec restart [--stash|--keep-dirty] [reason] | /spec reset | /spec config [set <field> <value>]"
}

func (s *specSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active session."})
		return m, nil
	}
	arg := strings.TrimSpace(strings.TrimPrefix(text, "/spec"))

	switch {
	case arg == "":
		if m.specPicker == nil {
			m.specPicker = NewSpecPicker(m.chatColumnWidth())
		}
		m.specPicker.Open(currentSpecStage(m.session))
		return m, nil

	case strings.EqualFold(arg, "status"):
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Spec stage: %s", specStageLabel(m.session))})
		return m, nil

	case strings.EqualFold(arg, "reset"):
		m.session.PermSvc().ResetSpec()
		m.messages = append(m.messages, displayMsg{role: "system", content: "Spec workflow reset — Write/Edit/Bash follow the normal autonomy tier again."})
		return m, nil

	case strings.HasPrefix(strings.ToLower(arg), "config"):
		return handleSpecConfig(m, arg)

	case strings.HasPrefix(strings.ToLower(arg), "mockup"):
		return handleSpecMockup(m, arg)

	case strings.EqualFold(arg, "phases"):
		return handleSpecPhases(m)

	case strings.EqualFold(arg, "next"):
		return handleSpecNext(m)

	case strings.EqualFold(arg, "run") || strings.HasPrefix(strings.ToLower(arg), "run "):
		return handleSpecRun(m, arg)

	case strings.EqualFold(arg, "restart") || strings.HasPrefix(strings.ToLower(arg), "restart "):
		return handleSpecRestart(m, arg)
	}

	m.session.PermSvc().SetSpecStage(safety.SpecStageProposal)
	m.messages = append(m.messages, displayMsg{role: "system", content: "Spec workflow started — Write/Edit/Bash are gated. Start with Proposal, then Specify + Design (parallel), then Plan, Tasks, and ApproveImplementation."})
	if arg == "" {
		return m, nil
	}
	return m.startPromptCommand("/spec", arg)
}

// handleSpecConfig processes /spec config subcommands.
func handleSpecConfig(m *chatModel, arg string) (tea.Model, tea.Cmd) {
	rest := strings.TrimSpace(strings.TrimPrefix(arg, "config"))
	parts := strings.Fields(rest)

	if len(parts) == 0 {
		// No sub-command: show current config
		cfg := spec.LoadSpecConfig()
		msg := "Spec configuration:\n" + cfg.Format()
		msg += "\n\nUse `/spec config set <field> <value>` to set a field."
		msg += "\nUse `/spec config list` to see available fields."
		msg += "\nThe agent can also use the `SpecConfig` tool to read/update config."
		m.messages = append(m.messages, displayMsg{role: "system", content: msg})
		return m, nil
	}

	switch strings.ToLower(parts[0]) {
	case "list":
		var b strings.Builder
		b.WriteString("Available config fields:\n\n")
		for _, f := range spec.SpecConfigFields() {
			b.WriteString(fmt.Sprintf("  %s (%s)\n    %s\n", f.Label, f.Key, f.Help))
			if len(f.Examples) > 0 {
				b.WriteString(fmt.Sprintf("    Examples: %s\n", strings.Join(f.Examples, ", ")))
			}
			b.WriteString("\n")
		}
		b.WriteString("Use `/spec config set <field> <value>` to set.\n")
		b.WriteString("Use value 'ai' to let the AI decide.")
		m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimSpace(b.String())})
		return m, nil

	case "get":
		cfg := spec.LoadSpecConfig()
		m.messages = append(m.messages, displayMsg{role: "system", content: "Spec configuration:\n" + cfg.Format()})
		return m, nil

	case "set":
		if len(parts) < 2 {
			m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /spec config set <field> <value>    e.g. /spec config set language Go"})
			return m, nil
		}
		field := strings.ToLower(parts[1])
		value := strings.Join(parts[2:], " ")

		// Validate field
		valid := false
		for _, f := range spec.SpecConfigFields() {
			if f.Key == field {
				valid = true
				break
			}
		}
		if !valid {
			msg := fmt.Sprintf("Unknown field %q. Available: ", field)
			var names []string
			for _, f := range spec.SpecConfigFields() {
				names = append(names, f.Key)
			}
			msg += strings.Join(names, ", ")
			m.messages = append(m.messages, displayMsg{role: "error", content: msg})
			return m, nil
		}

		cfg := spec.LoadSpecConfig()
		switch field {
		case "language":
			cfg.Language = value
		case "framework":
			cfg.Framework = value
		case "methodology":
			cfg.Methodology = value
		case "architecture":
			cfg.Architecture = value
		case "repo_structure":
			cfg.RepoStructure = value
		case "custom_prompt":
			cfg.CustomPrompt = value
		}

		if err := spec.SaveSpecConfig(cfg); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to save config: %v", err)})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Updated spec config: %s = %s\n\n%s", field, value, cfg.Format())})
		return m, nil

	default:
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Unknown config subcommand %q. Use: get, set, list", parts[0])})
		return m, nil
	}
}

func handleSpecMockup(m *chatModel, arg string) (tea.Model, tea.Cmd) {
	rest := strings.TrimSpace(arg[len("mockup"):])
	parts := strings.Fields(rest)

	slug := ""
	if m.session != nil && m.session.PermSvc() != nil {
		slug = m.session.PermSvc().SpecSlug()
	}
	if slug == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active spec slug. Start a spec with /spec <what to build> first."})
		return m, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to resolve working directory: %v", err)})
		return m, nil
	}
	mockupsDir := filepath.Join(cwd, ".reflect", "specs", slug, "mockups")

	sub := "open"
	if len(parts) > 0 {
		sub = strings.ToLower(parts[0])
	}
	switch sub {
	case "stop":
		if mockup.DefaultManager().Stop(slug) {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Stopped mockup preview server for %s.", slug)})
		} else {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("No running mockup preview server for %s.", slug)})
		}
		return m, nil

	case "list":
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to list mockups: %v", err)})
			return m, nil
		}
		if len(files) == 0 {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("No interactive mockups yet under .reflect/specs/%s/mockups/.", slug)})
			return m, nil
		}
		rec, approved, _ := mockup.LoadApproval(mockupsDir)
		status := "draft"
		if approved {
			status = "approved"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Mockups for %s (%s):\n", slug, status)
		for _, f := range files {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
		if rec.Notes != "" {
			fmt.Fprintf(&b, "Notes: %s\n", rec.Notes)
		}
		if srv, ok := mockup.DefaultManager().Get(slug); ok {
			fmt.Fprintf(&b, "Live preview: %s", srv.URL())
		} else {
			b.WriteString("Run `/spec mockup open` to launch the live-reload loopback preview.")
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimSpace(b.String())})
		return m, nil

	case "open", "preview":
		srv, err := mockup.DefaultManager().Ensure(slug, mockupsDir)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to start mockup preview server: %v", err)})
			return m, nil
		}
		targetURL := srv.URL()
		if len(parts) >= 2 {
			targetURL = srv.FileURL(parts[1])
		}
		if openErr := openBrowser(targetURL); openErr != nil {
			m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Mockup preview running (live reload): %s\n(Could not launch browser automatically: %v)", targetURL, openErr)})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Opened interactive mockup preview (live reload): %s\nUse `/spec mockup stop` to shut down the preview server.", targetURL)})
		return m, nil

	case "verify":
		targetFile := ""
		if len(parts) >= 2 {
			targetFile = parts[1]
		}
		verifyCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, verifyErr := tool.VerifySpecMockup(verifyCtx, slug, mockupsDir, targetFile, 1280, 800)
		if verifyErr != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Mockup verification failed: %v", verifyErr)})
			return m, nil
		}
		role := "system"
		if res.BrowserAvailable && !res.Passed {
			role = "error"
		}
		m.messages = append(m.messages, displayMsg{role: role, content: tool.FormatMockupVerifySummary(res)})
		return m, nil

	default:
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Unknown mockup subcommand %q. Use: open [file], list, verify [file], stop", parts[0])})
		return m, nil
	}
}

func handleSpecPhases(m *chatModel) (tea.Model, tea.Cmd) {
	slug := m.session.PermSvc().SpecSlug()
	if slug == "" {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No active spec. Start one with /spec <what to build>."})
		return m, nil
	}
	cur, total := m.session.PermSvc().SpecPhaseProgress()
	cwd, err := os.Getwd()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	data, err := os.ReadFile(filepath.Join(cwd, ".reflect", "specs", slug, "tasks.md")) // #nosec G304 -- active spec slug under cwd/.reflect/specs
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Spec %s — stage: %s (no tasks.md yet).", slug, specStageLabel(m.session))})
		return m, nil
	}
	tasks := spec.ParseTasks(string(data))
	var b strings.Builder
	fmt.Fprintf(&b, "Spec %s — stage: %s", slug, specStageLabel(m.session))
	if total > 0 {
		fmt.Fprintf(&b, " (Phase %d/%d)", cur, total)
	}
	b.WriteByte('\n')
	if len(tasks) == 0 {
		b.WriteString("No checkbox tasks found in tasks.md.")
	} else {
		lastPhase := ""
		for _, t := range tasks {
			if t.Phase != lastPhase {
				fmt.Fprintf(&b, "\n%s:\n", t.Phase)
				lastPhase = t.Phase
			}
			mark := " "
			if t.Completed {
				mark = "x"
			}
			fmt.Fprintf(&b, "  [%s] %s\n", mark, t.Description)
		}
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimSpace(b.String())})
	return m, nil
}

func handleSpecNext(m *chatModel) (tea.Model, tea.Cmd) {
	if m.session.PermSvc().SpecStage() != safety.SpecStageImplementing {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Spec is not in Implementing stage yet. Approve implementation first."})
		return m, nil
	}
	cur, total := m.session.PermSvc().AdvanceSpecPhase()
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Advanced spec to Phase %d/%d.", cur, total)})
	return m.startPromptCommand("/spec next", fmt.Sprintf("Implement and verify Phase %d/%d from tasks.md now.", cur, total))
}

func handleSpecRestart(m *chatModel, arg string) (tea.Model, tea.Cmd) {
	slug := m.session.PermSvc().SpecSlug()
	if slug == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active spec to restart. Start a spec with /spec <what to build> first."})
		return m, nil
	}
	tokens, err := splitQuotedArgs(strings.TrimSpace(arg[len("restart"):]))
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Invalid /spec restart arguments: %v", err)})
		return m, nil
	}
	var useStash, keepDirty bool
	var reasonParts []string
	for _, tok := range tokens {
		switch tok {
		case "--stash":
			useStash = true
		case "--keep-dirty":
			keepDirty = true
		default:
			if strings.HasPrefix(tok, "-") {
				m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Unknown /spec restart flag %q (use --stash or --keep-dirty)", tok)})
				return m, nil
			}
			reasonParts = append(reasonParts, tok)
		}
	}
	if useStash && keepDirty {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Cannot combine --stash and --keep-dirty on /spec restart."})
		return m, nil
	}
	reason := strings.TrimSpace(strings.Join(reasonParts, " "))
	if reason == "" {
		reason = "Restarted by user after previous attempt diverged."
	}
	cwd, err := os.Getwd()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to resolve cwd: %v", err)})
		return m, nil
	}

	dirtyCount, dirtyErr := gitWorkspaceDirtyCount(cwd)
	if dirtyErr == nil && dirtyCount > 0 && !useStash && !keepDirty {
		m.messages = append(m.messages, displayMsg{
			role: "error",
			content: fmt.Sprintf(
				"Workspace has %d uncommitted change(s) outside .reflect/.\nRe-run `/spec restart --stash` to snapshot them onto git stash first, or `/spec restart --keep-dirty` to leave them in the working tree.",
				dirtyCount,
			),
		})
		return m, nil
	}

	var stashRef string
	if dirtyErr == nil && dirtyCount > 0 && useStash {
		stashRef, err = gitStashNonReflect(cwd, slug)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to stash workspace changes before restart: %v", err)})
			return m, nil
		}
	}

	mockup.DefaultManager().Stop(slug)
	res, err := spec.ArchiveAndRestart(cwd, slug, spec.RestartOptions{
		Reason:      reason,
		KeepMockups: true,
	})
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Spec restart failed: %v", err)})
		return m, nil
	}
	if stashRef != "" && res.LearningsPath != "" {
		note := fmt.Sprintf("\n- Saved git stash `%s` (`git stash apply %s` to restore prior uncommitted edits).\n", stashRef, stashRef)
		if prev, readErr := os.ReadFile(res.LearningsPath); readErr == nil { // #nosec G304 -- path returned by spec.ArchiveAndRestart
			_ = os.WriteFile(res.LearningsPath, append(prev, []byte(note)...), 0o600)
		}
	}

	// Preserve the prior session on disk and start a clean thread pre-seeded with learnings.md.
	m.saveSession()
	sessionfeature.StopBackgroundWork(sessionfeature.CleanupHooks{
		LoopCancel: m.loopCancel, ParallelCancel: m.parallelCancel,
		SleepCancel: m.sleepCancel, WatcherStop: m.watcherStop,
	})
	m.loopCancel = nil
	m.parallelCancel = nil
	m.sleepCancel = nil
	m.watcherStop = nil
	m.invalidateViewportCache()
	m.messages = []displayMsg{{role: "welcome", content: m.welcomeCache}}
	if err := m.session.RestoreConversation(nil, nil); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	sid := genID()
	m.sessionID = sid
	m.session.SetPersistID(sid)
	if wal, walErr := session.NewWAL(sid); walErr == nil {
		m.wal = wal
	}
	m.termCtx.Reset()
	m.ghostText.Clear()
	m.session.PermSvc().RestartSpec(res.NewSlug)

	var summary strings.Builder
	fmt.Fprintf(&summary, "Restarted spec %s → %s (fresh session %s; stage reset to Proposal).\n", res.OldSlug, res.NewSlug, sid)
	if res.ArchiveDir != "" {
		fmt.Fprintf(&summary, "Archived previous attempt: %s\n", res.ArchiveDir)
	}
	fmt.Fprintf(&summary, "Seeded learnings: %s\n", res.LearningsPath)
	if res.MockupsCarried {
		summary.WriteString("Carried over existing mockups/ into the new spec.\n")
	}
	if stashRef != "" {
		fmt.Fprintf(&summary, "Shelved previous uncommitted changes onto git stash `%s` (restore via `git stash apply %s`).", stashRef, stashRef)
	} else {
		summary.WriteString("Git workspace files were left untouched.")
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: summary.String()})
	return m, nil
}

func gitWorkspaceDirtyCount(repoDir string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inside := exec.CommandContext(ctx, "git", "rev-parse", "--is-inside-work-tree")
	inside.Dir = repoDir
	if out, err := inside.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return 0, fmt.Errorf("not a git worktree")
	}
	st := exec.CommandContext(ctx, "git", "status", "--porcelain", "--", ".", ":(exclude).reflect")
	st.Dir = repoDir
	out, err := st.Output()
	if err != nil {
		return 0, err
	}
	trimmed := strings.TrimRight(string(out), "\r\n")
	if trimmed == "" {
		return 0, nil
	}
	return len(strings.Split(trimmed, "\n")), nil
}

func gitStashNonReflect(repoDir, slug string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	msg := fmt.Sprintf("reflect-spec-restart-%s", slug)
	push := exec.CommandContext(ctx, "git", "stash", "push", "-u", "-m", msg, "--", ".", ":(exclude).reflect") // #nosec G204 -- slug is session spec identifier; fixed git args
	push.Dir = repoDir
	if out, err := push.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git stash push: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	rev := exec.CommandContext(ctx, "git", "rev-parse", "--short", "stash@{0}")
	rev.Dir = repoDir
	out, err := rev.Output()
	if err != nil {
		return "stash@{0}", nil
	}
	return strings.TrimSpace(string(out)), nil
}

type specLoopDoneMsg struct {
	res engine.SpecLoopResult
	err error
}

type parsedSpecRunArgs struct {
	slug      string
	verifyCmd string
	sandbox   string
	maxTasks  int
	retries   int
	bestOf    int
	parallel  bool
}

func parseSpecRunArgs(args []string) (parsedSpecRunArgs, error) {
	var parsed parsedSpecRunArgs
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--slug" || strings.HasPrefix(tok, "--slug="):
			val, next, ok := consumeSpecFlagValue(args, i, "--slug")
			if !ok {
				return parsed, fmt.Errorf("--slug requires a value")
			}
			parsed.slug = val
			i = next
		case tok == "--verify" || strings.HasPrefix(tok, "--verify="):
			val, next, ok := consumeSpecFlagValue(args, i, "--verify")
			if !ok {
				return parsed, fmt.Errorf("--verify requires a shell command")
			}
			parsed.verifyCmd = val
			i = next
		case tok == "--max" || strings.HasPrefix(tok, "--max="):
			val, next, ok := consumeSpecFlagValue(args, i, "--max")
			if !ok {
				return parsed, fmt.Errorf("--max requires an integer")
			}
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return parsed, fmt.Errorf("invalid --max value %q (must be >= 1)", val)
			}
			parsed.maxTasks = n
			i = next
		case tok == "--retries" || strings.HasPrefix(tok, "--retries="):
			val, next, ok := consumeSpecFlagValue(args, i, "--retries")
			if !ok {
				return parsed, fmt.Errorf("--retries requires an integer")
			}
			n, err := strconv.Atoi(val)
			if err != nil {
				return parsed, fmt.Errorf("invalid --retries value %q", val)
			}
			parsed.retries = n
			i = next
		case tok == "--best-of" || strings.HasPrefix(tok, "--best-of="):
			val, next, ok := consumeSpecFlagValue(args, i, "--best-of")
			if !ok {
				return parsed, fmt.Errorf("--best-of requires an integer")
			}
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return parsed, fmt.Errorf("invalid --best-of value %q (must be >= 1)", val)
			}
			parsed.bestOf = n
			i = next
		case tok == "--parallel":
			parsed.parallel = true
		case tok == "--sandbox" || strings.HasPrefix(tok, "--sandbox="):
			val, next, ok := consumeSpecFlagValue(args, i, "--sandbox")
			if !ok {
				return parsed, fmt.Errorf("--sandbox requires a mode (auto|os|docker|off)")
			}
			parsed.sandbox = val
			i = next
		case strings.HasPrefix(tok, "-"):
			return parsed, fmt.Errorf("unknown /spec run flag %q", tok)
		default:
			if parsed.slug != "" {
				return parsed, fmt.Errorf("unexpected extra argument %q", tok)
			}
			parsed.slug = tok
		}
	}
	return parsed, nil
}

func consumeSpecFlagValue(args []string, idx int, flag string) (string, int, bool) {
	tok := args[idx]
	prefix := flag + "="
	if strings.HasPrefix(tok, prefix) {
		return strings.TrimPrefix(tok, prefix), idx, true
	}
	if idx+1 >= len(args) {
		return "", idx, false
	}
	return args[idx+1], idx + 1, true
}

func splitQuotedArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	inToken := false
	escaped := false

	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			inToken = true
		case r == '\\' && quote != '\'':
			escaped = true
			inToken = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped {
		return nil, fmt.Errorf("trailing backslash in arguments")
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote in arguments", quote)
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func handleSpecRun(m *chatModel, arg string) (tea.Model, tea.Cmd) {
	rawRest := strings.TrimSpace(arg[len("run"):])
	tokens, err := splitQuotedArgs(rawRest)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Invalid /spec run arguments: %v", err)})
		return m, nil
	}
	opts, err := parseSpecRunArgs(tokens)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("/spec run: %v", err)})
		return m, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to resolve cwd: %v", err)})
		return m, nil
	}
	slug := opts.slug
	if slug == "" {
		slug = m.session.PermSvc().SpecSlug()
	}
	if slug == "" {
		slug, _ = spec.LatestSpecWithTasks(cwd)
	}
	if slug == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No active spec with tasks.md found. Start or advance a spec with `/spec` first."})
		return m, nil
	}

	specDir, err := spec.SpecDirInRepo(cwd, slug)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("/spec run: %v", err)})
		return m, nil
	}
	tasksPath := filepath.Join(specDir, "tasks.md")
	tasksBytes, err := os.ReadFile(tasksPath) // #nosec G304 -- validated slug under .reflect/specs
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Spec %s has no tasks.md yet (%v).", slug, err)})
		return m, nil
	}
	tasks := spec.ParseTasks(string(tasksBytes))
	remaining := 0
	for _, t := range tasks {
		if !t.Completed {
			remaining++
		}
	}
	if remaining == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Spec %s: all tasks in tasks.md are already complete.", slug)})
		return m, nil
	}

	if m.loopCancel != nil {
		m.loopCancel()
	}
	loopCtx, loopCancel := context.WithCancel(context.Background())
	m.loopCancel = loopCancel

	cfg := engine.SpecLoopConfig{
		Slug:              slug,
		RepoDir:           cwd,
		MaxTasks:          opts.maxTasks,
		MaxRetriesPerTask: opts.retries,
		VerifyCmd:         opts.verifyCmd,
		BestOf:            opts.bestOf,
		Parallel:          opts.parallel,
		Sandbox:           opts.sandbox,
	}

	modeLabel := "one slice per fresh Session context"
	if opts.parallel {
		modeLabel = "parallel DAG worktrees + sequential merge"
	}
	m.messages = append(m.messages, displayMsg{
		role:    "system",
		content: fmt.Sprintf("Started fresh-context Ralph spec loop for %s (%d unchecked task(s); %s).", slug, remaining, modeLabel),
	})
	return m, func() tea.Msg {
		res, runErr := engine.RunSpecLoop(loopCtx, m.session, cfg)
		return specLoopDoneMsg{res: res, err: runErr}
	}
}

func formatSpecLoopSummary(res engine.SpecLoopResult, runErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ralph spec loop [%s] finished (%s):\n", res.Slug, res.StoppedReason)
	fmt.Fprintf(&b, "  Completed: %d | Failed: %d | Remaining: %d\n", res.CompletedCount, res.FailedCount, res.RemainingCount)
	for _, step := range res.Steps {
		status := "FAIL"
		if step.Verified {
			status = "PASS"
		}
		fmt.Fprintf(&b, "  - [%s] %s (attempts=%d)", status, step.Task.Description, step.Attempts)
		if !step.Verified && step.VerifyDetail != "" {
			fmt.Fprintf(&b, "\n      %s", step.VerifyDetail)
		}
		b.WriteByte('\n')
	}
	if runErr != nil {
		fmt.Fprintf(&b, "Error: %v\n", runErr)
	}
	return strings.TrimSpace(b.String())
}

func init() { subcommandRegistry.Register(&specSubcommand{}) }
