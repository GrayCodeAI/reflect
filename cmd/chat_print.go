package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	lipgloss "charm.land/lipgloss/v2"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	aiwatch "github.com/GrayCodeAI/reflect/internal/engine/io"
	"github.com/GrayCodeAI/reflect/internal/engine/lifecycle"
	chatfeature "github.com/GrayCodeAI/reflect/internal/features/chat"
	sessionfeature "github.com/GrayCodeAI/reflect/internal/features/session"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/session"
)

// Print mode and session persistence functions extracted from chat.go

func runPrint(text string) error {
	return runPrintWithMode(text, "")
}

// runPrintWithMode is runPrint with an optional forced work mode
// (e.g. engine.WorkModeReview for watch-mode AI? directives). An
// empty mode leaves the session's configured/resumed mode untouched,
// so every existing caller behaves exactly as before.
func runPrintWithMode(text string, mode engine.WorkMode) error {
	systemPrompt, err := buildSystemPrompt()
	if err != nil {
		return err
	}

	settings, err := loadEffectiveSettings()
	if err != nil {
		return err
	}
	effectiveModel, effectiveProvider := effectiveModelAndProvider(settings)
	registry, err := defaultRegistry(settings)
	if err != nil {
		return err
	}

	sess, cfgErr := newConfiguredReflectSession(settings, effectiveProvider, effectiveModel, systemPrompt, registry, logger.New(io.Discard, logger.Error))
	if cfgErr != nil {
		return cfgErr
	}
	if _, err := os.Getwd(); err != nil {
		return fmt.Errorf("resolve project directory: %w", err)
	}

	promptInput := openPromptInput()
	defer promptInput.close()
	configureInteractivePrompts(sess, promptInput)

	sessionID, _, lock, err := prepareSession(sess)
	if err != nil {
		return err
	}
	defer lock.Release()

	// Apply a forced work mode only now: session configuration sets
	// Act and prepareSession may restore a resumed session's saved
	// mode, and both must lose to an explicit caller mode (AI?
	// read-only). SetWorkMode switches the authoritative execution
	// restriction (ToolService.workModeRestriction) plus read-only
	// Bash, so mutating tools are denied at the engine layer, not
	// merely by prompt text. The mode's system-prompt addon is
	// re-derived at stream time, so setting it here is enough.
	if err := applyPrintWorkMode(sess, mode); err != nil {
		return err
	}

	sess.AddUser(text)

	// Wire timeout if --timeout flag is set
	ctx, endInterruptible := interruptible(context.Background())
	defer endInterruptible()
	var countdown bool
	if timeout > 0 {
		cfg := lifecycle.TimeoutConfig{Total: timeout, Countdown: true}
		var cancel context.CancelFunc
		ctx, cancel = lifecycle.WithTimeout(ctx, cfg)
		defer cancel()
		countdown = cfg.Countdown
	}

	ch, streamErrors := chatfeature.StreamChannel(ctx, sess)

	var printed strings.Builder
	var countdownShown bool
	var lastUsage *engine.StreamUsage
	turns := 1 // One print invocation is one user turn, even if usage arrives in parts.
	started := time.Now()
	// The partial answer is printed and saved like a whole one, but the run
	// fails: scripts must not take it for a finished task.
	finish := func(failure error) error {
		signalled := interruptedBy(ctx)
		if failure != nil && signalled != nil {
			failure = signalled
		}
		switch outputFormat {
		case "text":
			if printed.Len() > 0 || failure == nil {
				finishPrintTextResponse(printed.String())
			}
			printTextUsageFooter(lastUsage, started, turns, effectiveModel)
		case "transcript":
			printTranscript(sessionID, effectiveModel, printed.String(), lastUsage, started, turns)
		case "json", "stream-json":
			writePrintResult(printed.String(), sessionID, sess, failure)
		}
		if !noSessionPersistence {
			saveRelaySession(sessionID, sess, lock)
			if signalled != nil && outputFormat == "text" {
				_, _ = fmt.Fprintf(os.Stderr, "The session is saved. Go on with: reflect --resume %s\n", sessionID)
			}
		}
		return failure
	}
	for ev := range ch {
		switch ev.Type {
		case "content":
			if outputFormat == "text" && !printMarkdown {
				fmt.Print(ev.Content)
			} else if outputFormat == "stream-json" {
				writePrintEvent(sessionID, "content", ev.Content, "")
			}
			printed.WriteString(ev.Content)
			// Honour the Countdown flag (was previously set but unread):
			// surface the remaining time budget once, on the first content.
			if countdown && !countdownShown {
				if rem := lifecycle.RemainingTime(ctx); rem != "" {
					fmt.Fprintf(os.Stderr, "%s\n", auditTint("[time remaining] "+rem, warnAmber))
					countdownShown = true
				}
			}
		case "tool_use":
			if outputFormat == "stream-json" {
				writePrintEvent(sessionID, "tool_use", "", ev.ToolName)
			} else if !IsQuiet() {
				_, _ = fmt.Fprintf(os.Stderr, "\n%s\n", auditTint("["+ev.ToolName+"]", infoSky))
			}
		case "tool_result":
			content := ev.Content
			// Rune-based truncation to avoid splitting multi-byte UTF-8.
			if utf8.RuneCountInString(content) > 500 {
				content = string([]rune(content)[:500]) + "..."
			}
			if outputFormat == "stream-json" {
				writePrintEvent(sessionID, "tool_result", content, ev.ToolName)
			} else if !IsQuiet() {
				_, _ = fmt.Fprintf(os.Stderr, "%s %s\n", auditTint("["+ev.ToolName+"]", infoSky), content)
			}
		case "usage":
			if ev.Usage != nil {
				lastUsage = mergePrintUsage(lastUsage, ev.Usage)
			}
			if outputFormat == "stream-json" && ev.Usage != nil {
				writePrintUsageEvent(sessionID, ev.Usage)
			}
		case "error":
			return finish(errors.New(ev.Content))
		case "done":
			return finish(ev.Incomplete())
		}
	}
	if err := <-streamErrors; err != nil {
		return finish(err)
	}
	return finish(errors.New("the run ended without a result"))
}

// applyPrintWorkMode forces mode on a print session when mode is
// non-empty; an empty mode is a no-op so normal (non-watch) print
// runs keep their configured/resumed work mode.
func applyPrintWorkMode(sess *engine.Session, mode engine.WorkMode) error {
	if mode == "" {
		return nil
	}
	return sess.SetWorkMode(mode)
}

// Anthropic streams input and output usage in separate events. The footer and
// transcript show the total for this invocation, not only the last event.
func mergePrintUsage(total, next *engine.StreamUsage) *engine.StreamUsage {
	if next == nil {
		return total
	}
	if total == nil {
		total = &engine.StreamUsage{}
	}
	total.PromptTokens += next.PromptTokens
	total.CompletionTokens += next.CompletionTokens
	total.CacheReadTokens += next.CacheReadTokens
	total.CacheWriteTokens += next.CacheWriteTokens
	if next.Provider != "" {
		total.Provider = next.Provider
	}
	if next.Model != "" {
		total.Model = next.Model
	}
	return total
}

// Plain text has already been streamed to stdout; only a trailing newline may
// be needed. Markdown mode buffers content so it can be rendered once here.
func finishPrintTextResponse(response string) {
	if printMarkdown {
		printTextResponse(response)
		return
	}
	if !strings.HasSuffix(response, "\n") {
		fmt.Println()
	}
}

func writePrintUsageEvent(sessionID string, usage *engine.StreamUsage) {
	usageEvent := map[string]int{
		"prompt_tokens":     usage.PromptTokens,
		"completion_tokens": usage.CompletionTokens,
	}
	event := map[string]interface{}{
		"type":       "usage",
		"uuid":       genID(),
		"session_id": sessionID,
		"usage":      usageEvent,
	}
	if usage.CacheReadTokens > 0 {
		usageEvent["cache_read_tokens"] = usage.CacheReadTokens
	}
	if usage.CacheWriteTokens > 0 {
		usageEvent["cache_write_tokens"] = usage.CacheWriteTokens
	}
	data, _ := json.Marshal(event)
	fmt.Println(string(data))
}

// printTextUsageFooter renders a muted token/elapsed summary to stderr after a
// one-shot text-mode run. It writes to stderr so stdout stays pure for scripts,
// and is skipped entirely when no usage event was received or --quiet is set.
func printTextUsageFooter(usage *engine.StreamUsage, started time.Time, turns int, model string) {
	if usage == nil || IsQuiet() {
		return
	}
	parts := []string{fmt.Sprintf("%d in · %d out", usage.PromptTokens, usage.CompletionTokens)}
	if usage.CacheReadTokens > 0 || usage.CacheWriteTokens > 0 {
		parts = append(parts, fmt.Sprintf("cache %d read · %d write", usage.CacheReadTokens, usage.CacheWriteTokens))
	}
	parts = append(parts, fmt.Sprintf("%d turn(s)", turns))
	parts = append(parts, time.Since(started).Round(time.Second).String())
	if model != "" {
		parts = append(parts, model)
	}
	_, _ = fmt.Fprintf(os.Stderr, "%s\n", auditTint("tokens: "+strings.Join(parts, " · "), textMuted))
}

// printTranscript emits a plain, timestamped transcript of the turn to stdout.
// It is the "transcript" output format: human-readable, stable, and free of
// ANSI so it can be pasted into a bug report or piped to a file.
func printTranscript(sessionID, model, response string, usage *engine.StreamUsage, started time.Time, turns int) {
	var b strings.Builder
	fmt.Fprintf(&b, "# reflect transcript\n")
	fmt.Fprintf(&b, "session: %s\n", sessionID)
	if model != "" {
		fmt.Fprintf(&b, "model:   %s\n", model)
	}
	fmt.Fprintf(&b, "started: %s\n", started.Format(time.RFC3339))
	fmt.Fprintf(&b, "turns:   %d\n", turns)
	if usage != nil {
		fmt.Fprintf(&b, "tokens:  %d in · %d out\n", usage.PromptTokens, usage.CompletionTokens)
	}
	fmt.Fprintf(&b, "\n---\n\n")
	b.WriteString(strings.TrimRight(response, "\n"))
	b.WriteString("\n")
	fmt.Print(b.String())
}

// printTextResponse emits the final text-mode response, rendering markdown to
// styled ANSI when --markdown is set and color is enabled. Raw markdown is
// preserved for piped/NO_COLOR output so scripts stay machine-parseable.
func printTextResponse(s string) {
	s = renderPrintResponse(s, printMarkdown, ShouldColor())
	fmt.Print(s)
	if !strings.HasSuffix(s, "\n") {
		fmt.Println()
	}
}

// renderPrintResponse applies markdown rendering when both markdown and color
// are requested; otherwise it returns the raw response unchanged.
func renderPrintResponse(s string, markdown, color bool) string {
	if !markdown || !color || s == "" {
		return s
	}
	w, _ := TermSize()
	if w <= 0 {
		w = 80
	}
	return renderMarkdown(s, w)
}

func writePrintResult(result, sessionID string, sess *engine.Session, failure error) {
	event := map[string]interface{}{
		"type":           "result",
		"subtype":        "success",
		"is_error":       failure != nil,
		"result":         result,
		"session_id":     sessionID,
		"uuid":           genID(),
		"total_cost_usd": sess.CostValue().Total(),
	}
	if failure != nil {
		event["subtype"] = "error_during_execution"
		event["errors"] = []string{failure.Error()}
	}
	if outputFields != "" {
		event = filterFields(event, parseFieldList(outputFields))
	}
	data, _ := json.Marshal(event)
	fmt.Println(string(data))
}

// parseFieldList splits a comma-separated field list into a set.
func parseFieldList(fields string) map[string]bool {
	set := make(map[string]bool)
	for _, f := range strings.Split(fields, ",") {
		f = strings.TrimSpace(f)
		if f != "" {
			set[f] = true
		}
	}
	return set
}

// filterFields returns a new map containing only the whitelisted fields.
// The "type" field is always included since it identifies the event kind.
func filterFields(event map[string]interface{}, fields map[string]bool) map[string]interface{} {
	if len(fields) == 0 {
		return event
	}
	filtered := make(map[string]interface{}, len(fields)+1)
	// Always preserve "type" so the event kind is identifiable.
	fields["type"] = true
	for k, v := range event {
		if fields[k] {
			filtered[k] = v
		}
	}
	return filtered
}

func writePrintEvent(sessionID, eventType, content, toolName string) {
	event := map[string]string{
		"type":       eventType,
		"uuid":       genID(),
		"session_id": sessionID,
	}
	if content != "" {
		event["content"] = content
	}
	if toolName != "" {
		event["tool_name"] = toolName
	}
	data, _ := json.Marshal(event)
	fmt.Println(string(data))
}

func saveRelaySession(id string, sess *engine.Session, lock *session.LockFile) {
	wal := sess.Persistence().WAL()
	mark := wal.Mark()
	raw := sess.RawMessages()
	if len(raw) == 0 {
		return
	}
	usage := sess.CostValue().Snapshot()
	_ = sessionfeature.Save(sessionfeature.Snapshot{
		ID:               id,
		Model:            sess.Model(),
		Provider:         sess.Provider(),
		WorkMode:         string(sess.WorkMode()),
		SpentUSD:         sess.SpentUSD(),
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
		Messages:         raw,
		Events:           sess.JournalWire(),
		Created:          time.Now(),
		Lock:             lock,
		WAL:              wal,
		Mark:             mark,
	})
}

// runRepl starts an interactive REPL mode for multi-turn conversation without TUI.
func runRepl() error {
	fmt.Fprintln(os.Stderr, auditTint("Reflect REPL", textPrimary)+auditTint(" — type 'exit' or 'quit' to leave, 'help' for commands", textMuted))
	fmt.Fprintln(os.Stderr)

	systemPrompt, err := buildSystemPrompt()
	if err != nil {
		return err
	}

	settings, err := loadEffectiveSettings()
	if err != nil {
		return err
	}

	effectiveModel, effectiveProvider := effectiveModelAndProvider(settings)
	registry, err := defaultRegistry(settings)
	if err != nil {
		return err
	}

	sess, cfgErr := newConfiguredReflectSession(settings, effectiveProvider, effectiveModel, systemPrompt, registry, logger.New(io.Discard, logger.Error))
	if cfgErr != nil {
		return cfgErr
	}
	if _, err := os.Getwd(); err != nil {
		return fmt.Errorf("resolve project directory: %w", err)
	}

	promptInput := openPromptInput()
	defer promptInput.close()
	configureInteractivePrompts(sess, promptInput)

	reader := bufio.NewReader(os.Stdin)

	sessionID, _, lock, err := prepareSession(sess)
	if err != nil {
		return err
	}
	defer lock.Release()

	if recordPath != "" {
		restoreRec, recErr := startRecording(recordPath)
		if recErr != nil {
			return fmt.Errorf("record: %w", recErr)
		}
		defer restoreRec()
	}

	ctx := context.Background()
	var countdown bool
	if timeout > 0 {
		cfg := lifecycle.TimeoutConfig{Total: timeout, Countdown: true}
		var cancel context.CancelFunc
		ctx, cancel = lifecycle.WithTimeout(ctx, cfg)
		defer cancel()
		countdown = cfg.Countdown
	}

	for {
		_, _ = fmt.Fprint(os.Stderr, "\n> ")
		input, err := reader.ReadString('\n')
		if err != nil && (input == "" || !errors.Is(err, io.EOF)) {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(os.Stderr, "")
				return nil
			}
			return err
		}
		input = strings.TrimSpace(input)
		if input == "" {
			continue
		}
		if input == "exit" || input == "quit" {
			fmt.Fprintln(os.Stderr, "Goodbye!")
			return nil
		}
		if input == "help" {
			fmt.Fprintln(os.Stderr, "Commands:")
			fmt.Fprintln(os.Stderr, "  exit, quit  - Leave REPL")
			fmt.Fprintln(os.Stderr, "  help        - Show this help")
			fmt.Fprintln(os.Stderr, "  /tools      - List available tools")
			fmt.Fprintln(os.Stderr, "  /models     - List available models")
			fmt.Fprintln(os.Stderr, "  /session    - Show session info")
			fmt.Fprintln(os.Stderr, "")
			continue
		}
		if output, handled, builtinErr := replBuiltinResponse(input, sess, settings, sessionID); handled {
			if builtinErr != nil {
				fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("Error: %v", builtinErr), errorCoral))
				continue
			}
			if output != "" {
				_, _ = fmt.Fprintln(replOut, output)
			}
			continue
		}

		sess.AddUser(input)

		ch, streamErrors := chatfeature.StreamChannel(ctx, sess)

		var printed strings.Builder
		var countdownShown bool
		for ev := range ch {
			switch ev.Type {
			case "content":
				if outputFormat == "text" {
					_, _ = fmt.Fprint(replOut, ev.Content)
				} else if outputFormat == "stream-json" {
					writePrintEvent(sessionID, "content", ev.Content, "")
				}
				printed.WriteString(ev.Content)
				if countdown && !countdownShown {
					if rem := lifecycle.RemainingTime(ctx); rem != "" {
						fmt.Fprintf(os.Stderr, "[time remaining] %s\n", rem)
						countdownShown = true
					}
				}
			case "tool_use":
				if outputFormat == "stream-json" {
					writePrintEvent(sessionID, "tool_use", "", ev.ToolName)
				} else {
					_, _ = fmt.Fprintf(os.Stderr, "\n[%s]\n", ev.ToolName)
				}
			case "tool_result":
				content := ev.Content
				// Rune-based truncation to avoid splitting multi-byte UTF-8.
				if utf8.RuneCountInString(content) > 500 {
					content = string([]rune(content)[:500]) + "..."
				}
				if outputFormat == "stream-json" {
					writePrintEvent(sessionID, "tool_result", content, ev.ToolName)
				} else {
					_, _ = fmt.Fprintf(os.Stderr, "[%s] %s\n", ev.ToolName, content)
				}
			case "usage":
				if outputFormat == "stream-json" && ev.Usage != nil {
					writePrintUsageEvent(sessionID, ev.Usage)
				}
			case "error", "done":
				failure := ev.Incomplete()
				if ev.Type == "error" {
					failure = errors.New(ev.Content)
				}
				switch outputFormat {
				case "text":
					if !strings.HasSuffix(printed.String(), "\n") {
						fmt.Println()
					}
				case "json", "stream-json":
					writePrintResult(printed.String(), sessionID, sess, failure)
				}
				if failure != nil {
					fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("Error: %v", failure), errorCoral))
				}
				if !noSessionPersistence {
					saveRelaySession(sessionID, sess, lock)
				}
			}
		}
		if err := <-streamErrors; err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("Error: %v", err), errorCoral))
		}
	}
}

func replBuiltinResponse(input string, sess *engine.Session, settings reflectconfig.Settings, sessionID string) (string, bool, error) {
	switch strings.TrimSpace(input) {
	case "/tools":
		if p := mountedHarness.Load(); p != nil && p.Choice("tools") != "tools.standard" && sess != nil {
			return formatReplacementTools(sess.Tools().Registry().PrimaryTools()), true, nil
		}
		return builtInToolsSummary(), true, nil
	case "/session":
		var b strings.Builder
		b.WriteString("Session info:\n")
		b.WriteString(fmt.Sprintf("  ID: %s\n", sessionID))
		b.WriteString(fmt.Sprintf("  Provider: %s\n", sess.Provider()))
		b.WriteString(fmt.Sprintf("  Model: %s\n", sess.Model()))
		b.WriteString(fmt.Sprintf("  Messages: %d", len(sess.RawMessages())))
		return b.String(), true, nil
	case "/models":
		return replModelsSummary(settings, sess.Provider())
	default:
		return "", false, nil
	}
}

func replModelsSummary(settings reflectconfig.Settings, sessionProvider string) (string, bool, error) {
	providerName := effectiveProviderForREPL(settings, sessionProvider)
	if providerName == "" {
		return "No active provider selected. Set one with `reflect config provider <name>` or start REPL with `--provider`.", true, nil
	}
	models, err := reflectconfig.FetchModelsForProvider(providerName)
	if err != nil {
		return "", true, err
	}
	if len(models) == 0 {
		if providerName == "" {
			return "No models available in the catalog cache.", true, nil
		}
		return fmt.Sprintf("No models available in the catalog cache for provider %q.", providerName), true, nil
	}

	rows := make([]modelTableRow, len(models))
	for i, m := range models {
		rows[i] = modelTableRowFromCatalogEntry(m)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("%d models", len(models)))
	if providerName != "" {
		b.WriteString(fmt.Sprintf(" for provider %q", providerName))
	}
	b.WriteString("\n")
	b.WriteString(formatModelTablePlain(rows))
	return b.String(), true, nil
}

func effectiveProviderForREPL(settings reflectconfig.Settings, sessionProvider string) string {
	if provider != "" {
		return strings.TrimSpace(provider)
	}
	if settings.Provider != "" {
		return strings.TrimSpace(settings.Provider)
	}
	return strings.TrimSpace(sessionProvider)
}

func formatModelTablePlain(rows []modelTableRow) string {
	layout := computeModelTableLayout(100, rows)
	header := lipgloss.NewStyle().Bold(true)
	meta := lipgloss.NewStyle()

	var b strings.Builder
	b.WriteString(renderModelTableHeader(layout, header, meta))
	for _, row := range rows {
		b.WriteByte('\n')
		b.WriteString(renderModelTableRow(row, false, false, layout, lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), meta, meta))
	}
	return b.String()
}

// watchIgnoreDirs are directory names skipped when scanning for AI directives.
var watchIgnoreDirs = []string{".git", "node_modules", "vendor", "__pycache__", ".reflect"}

// runWatch watches the working directory for AI!/AI? comment directives and
// dispatches a targeted LLM edit for each one as files change (Aider-style
// "watch files" flow). For AI! directives the agent acts immediately; for AI?
// directives it answers the embedded question. After a successful dispatch the AI
// comment token is stripped from the file.
//
// If an initialPrompt is supplied it is run once up front (preserving the prior
// behaviour of seeding the session). Detection prefers the event-driven fsnotify
// backend (io.AIWatcher.StartFsnotify); if that backend is unavailable on the
// platform it falls back to a 2s polling loop.
func runWatch(initialPrompt string) error {
	// Optional initial run to seed context, matching the prior behaviour.
	if strings.TrimSpace(initialPrompt) != "" {
		if err := runWatched(initialPrompt, ""); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", auditTint("Initial run failed: "+err.Error(), errorCoral))
		}
	}

	root := "."
	fmt.Fprintln(os.Stderr, "\n"+auditTint("[Watching for AI!/AI? comment directives — press Ctrl+C to stop]", textPrimary))

	// Process any directives already present before the first change event.
	if n := processAIDirectives(root, watchIgnoreDirs); n > 0 {
		fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("[%s] processed %d AI directive(s)", time.Now().Format("15:04:05"), n), textPrimary))
	}

	// Prefer the fsnotify event-driven backend. The AI!/AI? directive grammar
	// differs from AIWatcher's ai: grammar, so we hook OnChange (fires once per
	// debounced filesystem-change burst) and run our own directive sweep — rather
	// than relying on OnComment, which only matches ai: comments.
	watcher := aiwatch.NewAIWatcher(root, nil)
	watcher.OnChange = func() {
		if n := processAIDirectives(root, watchIgnoreDirs); n > 0 {
			fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("[%s] processed %d AI directive(s)", time.Now().Format("15:04:05"), n), textPrimary))
		}
	}

	ctx := context.Background()
	if err := watcher.StartFsnotify(ctx); err != nil {
		// fsnotify unavailable — fall back to the polling backstop.
		fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("[watch] fsnotify unavailable (%v), using polling fallback", err), warnAmber))
		return runWatchPolling(root)
	}
	return nil
}

// runWatched is runPrintWithMode for a run that watching started. A signal ends
// watching too, and not only the run.
func runWatched(text string, mode engine.WorkMode) error {
	err := runPrintWithMode(text, mode)
	var signalled *ExitCodeError
	if errors.As(err, &signalled) {
		signalled.Exit()
	}
	return err
}

// runWatchPolling is the polling backstop used when the fsnotify backend is not
// available. It re-scans the tree every 2 seconds and processes any directives
// found in files modified since the last sweep.
func runWatchPolling(root string) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	lastMod := getLastModTime(root)
	for range ticker.C {
		currentMod := getLastModTime(root)
		if currentMod.After(lastMod) {
			lastMod = currentMod
			if n := processAIDirectives(root, watchIgnoreDirs); n > 0 {
				fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("[%s] processed %d AI directive(s)", time.Now().Format("15:04:05"), n), textPrimary))
			}
		}
	}
	return nil
}

func getLastModTime(root string) time.Time {
	var latest time.Time
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return latest
}
