package cmd

import (
	"context"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/automemory"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

// memoryEditDoneMsg arrives after $EDITOR exits via tea.ExecProcess.
type memoryEditDoneMsg struct {
	path string
	err  error
}

// memorySubcommand implements the /memory slash command (P1-7/G19
// editor-lite): view/list the bounded memory index and topic files,
// and edit them in $EDITOR (tea.ExecProcess suspends the TUI).
//
//	/memory              index + topics summary, then AGENTS.md
//	/memory list         index entries
//	/memory show <slug>  one topic body
//	/memory edit         edit MEMORY.md in $EDITOR
//	/memory edit <slug>  edit a topic file in $EDITOR
type memorySubcommand struct{}

func (m *memorySubcommand) Name() string { return "memory" }
func (m *memorySubcommand) Aliases() []string {
	return nil
}

func (m *memorySubcommand) Description() string {
	return "view/edit bounded memory index and topics"
}

func (m *memorySubcommand) Usage() string {
	return "[list|show <slug>|edit [slug]]"
}

func memoryStore() *automemory.Store { return automemory.NewStore("") }

func (m *memorySubcommand) Handle(ml *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	store := memoryStore()
	cmd := strings.ToLower(strings.TrimSpace(firstArg(args, text)))
	rest := argsAfter(args, text)

	switch cmd {
	case "", "list":
		ml.messages = append(ml.messages, displayMsg{role: "system", content: memoryListText(store, cmd == "")})
		if cmd == "" {
			ml.messages = append(ml.messages, displayMsg{role: "system", content: agentsMDText()})
		}
		return ml, nil
	case "show":
		if len(rest) == 0 {
			ml.messages = append(ml.messages, displayMsg{role: "system", content: "Usage: /memory show <slug> (slugs come from /memory list)"})
			return ml, nil
		}
		entry, body, err := store.Get(rest[0])
		if err != nil {
			ml.messages = append(ml.messages, displayMsg{role: "system", content: fmt.Sprintf("Memory topic %q: %v", rest[0], err)})
			return ml, nil
		}
		ml.messages = append(ml.messages, displayMsg{role: "system", content: fmt.Sprintf("# %s (%s)\n\n%s", entry.Title, entry.Slug, body)})
		return ml, nil
	case "edit":
		target, err := memoryEditTarget(store, rest)
		if err != nil {
			ml.messages = append(ml.messages, displayMsg{role: "system", content: err.Error()})
			return ml, nil
		}
		editorCmd, err := memoryEditorCmd(target)
		if err != nil {
			ml.messages = append(ml.messages, displayMsg{role: "system", content: fmt.Sprintf("Cannot edit %s: %v (edit the file directly)", target, err)})
			return ml, nil
		}
		path := target
		return ml, tea.ExecProcess(editorCmd, func(err error) tea.Msg {
			return memoryEditDoneMsg{path: path, err: err}
		})
	default:
		ml.messages = append(ml.messages, displayMsg{role: "system", content: "Usage: /memory [list|show <slug>|edit [slug]]"})
		return ml, nil
	}
}

// args is authoritative (tokens after the command name, per the
// ChatSubcommand contract); text includes "/memory" itself and must
// not be re-parsed for the verb.
func firstArg(args []string, _ string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

func argsAfter(args []string, _ string) []string {
	if len(args) > 1 {
		return args[1:]
	}
	return nil
}

func agentsMDText() string {
	// P0-2 labeled multi-level loader output (per-path ## sections),
	// preserving the #2 /memory behaviour below the #13 memory index.
	md := reflectconfig.FormatInstructions(reflectconfig.LoadInstructionFiles())
	if strings.TrimSpace(md) == "" {
		return "No AGENTS.md project instructions found."
	}
	return md
}

func memoryListText(store *automemory.Store, includeHint bool) string {
	entries, err := store.List()
	if err != nil {
		return fmt.Sprintf("Cannot read memory index at %s: %v", store.IndexPath(), err)
	}
	var b strings.Builder
	if _, err := store.LoadForPrompt(); err != nil {
		fmt.Fprintf(&b, "Memory index at %s is OVER BUDGET: %v\nConsolidate with /memory edit, or remove entries.\n\n", store.IndexPath(), err)
	}
	if len(entries) == 0 {
		fmt.Fprintf(&b, "No bounded memory entries yet (index: %s).", store.IndexPath())
		b.WriteString(unindexedTopicsText(store))
		if automemory.IsEnabled() {
			b.WriteString("\nThe model can add entries with the Memory tool; /memory edit opens the index in $EDITOR.")
		} else {
			b.WriteString("\nMemory tool is OFF by default: enable with memory_tool setting or REFLECT_MEMORY_TOOL=1. /memory edit still edits the store directly.")
		}
		return b.String()
	}
	b.WriteString("Bounded memory (index entries; /memory show <slug> for a topic):\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "- %s: %s — %s\n", e.Slug, e.Title, e.Summary)
	}
	b.WriteString(unindexedTopicsText(store))
	if includeHint {
		if automemory.IsEnabled() {
			b.WriteString("\nMemory tool: ON (model may add/patch/remove; topics load via Memory get).")
		} else {
			b.WriteString("\nMemory tool is OFF by default (enable: memory_tool setting or REFLECT_MEMORY_TOOL=1); edits here still apply.")
		}
		b.WriteString("\n/memory edit [slug] opens $EDITOR. Index: " + store.IndexPath())
	}
	return strings.TrimSpace(b.String())
}

// unindexedTopicsText renders on-disk topic files the index does not
// reference (hand-created orphans) so they are discoverable from /memory
// list even though only /memory show <slug> could reach them before. A read
// error is surfaced as a note and never fails the whole listing.
func unindexedTopicsText(store *automemory.Store) string {
	orphans, err := store.UnindexedTopicSlugs()
	if err != nil {
		return fmt.Sprintf("\nUnindexed topic files: cannot read topics directory: %v\n", err)
	}
	if len(orphans) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nUnindexed topic files (on disk but not in the index; /memory show <slug> can read them — add an index line via /memory edit to adopt):\n")
	for _, slug := range orphans {
		fmt.Fprintf(&b, "- %s (unindexed)\n", slug)
	}
	return b.String()
}

func memoryEditTarget(store *automemory.Store, rest []string) (string, error) {
	if len(rest) == 0 || rest[0] == "index" {
		if err := os.MkdirAll(filepath.Dir(store.IndexPath()), 0o750); err != nil {
			return "", err
		}
		if _, err := os.Stat(store.IndexPath()); os.IsNotExist(err) {
			if err := os.WriteFile(store.IndexPath(), []byte("# Memory Index\n"), 0o600); err != nil {
				return "", err
			}
		}
		return store.IndexPath(), nil
	}
	slug := rest[0]
	if err := automemory.ValidateSlug(slug); err != nil {
		return "", fmt.Errorf("invalid slug: %w", err)
	}
	if _, err := os.Stat(store.TopicPath(slug)); err != nil {
		return "", fmt.Errorf("memory topic %q not found (see /memory list): %w", slug, err)
	}
	return store.TopicPath(slug), nil
}

// memoryEditorCmd builds the $EDITOR invocation. $EDITOR may contain
// arguments ("code --wait"); fields are split simply. Falls back to vi.
func memoryEditorCmd(path string) (*osexec.Cmd, error) {
	editor := strings.TrimSpace(os.Getenv("EDITOR"))
	if editor == "" {
		editor = "vi"
	}
	fields := strings.Fields(editor)
	if len(fields) == 0 {
		return nil, fmt.Errorf("empty EDITOR")
	}
	args := append(fields[1:], path)
	return osexec.CommandContext(context.Background(), fields[0], args...), nil // #nosec G204 -- editor is the user's own $EDITOR; path is our memory store file
}

func init() {
	subcommandRegistry.Register(&memorySubcommand{})
}
