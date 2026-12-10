package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/automemory"
)

// MemoryTool is the model-callable bounded auto-memory tool (P1-7/G19).
// It is DEFAULT OFF: when disabled it must not be registered in the
// catalog (see cmd nativeToolPlugins available gate), and Execute
// also fails closed if invoked while disabled.
//
// Actions: add, patch, remove, list, get. The store keeps a small
// budget-capped index (MEMORY.md, injected at session start) plus
// topic files loaded on demand via get. Index overflow returns an
// explicit error forcing consolidation — nothing is evicted silently.
type MemoryTool struct {
	// Dir overrides the store root (tests). Empty = user state default.
	Dir string
	// EnabledFn overrides the enable check (tests). Nil = automemory.IsEnabled.
	EnabledFn func() bool
}

func (MemoryTool) Name() string      { return "Memory" }
func (MemoryTool) Aliases() []string { return []string{"memory"} }
func (MemoryTool) Description() string {
	return "Manage bounded long-term memory: add/patch/remove/list entries and get a topic body on demand. " +
		"The index is budget-capped; overflow errors require consolidation (patch shorter or remove entries) — entries are never evicted silently."
}

// MemoryInput is the typed input for MemoryTool.
type MemoryInput struct {
	Action  string `json:"action"`
	Slug    string `json:"slug,omitempty"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary,omitempty"`
	Content string `json:"content,omitempty"`
	// Pointer variants distinguish "unset" from "empty" for patch.
	TitlePtr   *string `json:"-"`
	SummaryPtr *string `json:"-"`
	ContentPtr *string `json:"-"`
}

func (MemoryTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":  {Type: "string", Description: "One of: add, patch, remove, list, get"},
			"slug":    {Type: "string", Description: "Topic slug (lowercase kebab-case), required except for list"},
			"title":   {Type: "string", Description: "Topic title (add; optional on patch)"},
			"summary": {Type: "string", Description: "One-line index summary, max 280 chars (add; optional on patch)"},
			"content": {Type: "string", Description: "Topic body markdown (add; optional on patch, replaces body)"},
		},
		Required: []string{"action"},
	}
}

func (MemoryTool) Parameters() map[string]interface{} {
	return memoryToolSchema.ToJSONSchema()
}

var memoryToolSchema = MemoryTool{}.Schema()

func (t MemoryTool) enabled() bool {
	if t.EnabledFn != nil {
		return t.EnabledFn()
	}
	return automemory.IsEnabled()
}

// EnabledForCatalog reports whether the tool should be registered.
// The catalog gate calls this so a disabled memory tool is absent
// from the model-visible catalog entirely.
func (t MemoryTool) EnabledForCatalog() bool { return t.enabled() }

func (t MemoryTool) store() *automemory.Store {
	return automemory.NewStore(t.Dir)
}

func (t MemoryTool) Execute(_ context.Context, input json.RawMessage) (string, error) {
	if !t.enabled() {
		return "", fmt.Errorf("memory tool is disabled (default off): enable with the memory_tool setting or REFLECT_MEMORY_TOOL=1")
	}
	var p MemoryInput
	if len(input) > 0 {
		var err error
		p, err = DecodeInput[MemoryInput]("Memory", input)
		if err != nil {
			return "", err
		}
	}
	// Capture presence for patch semantics: re-decode into a raw map.
	present := map[string]bool{}
	if len(input) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(input, &raw); err == nil {
			for k := range raw {
				present[k] = true
			}
		}
	}
	store := t.store()
	action := strings.ToLower(strings.TrimSpace(p.Action))
	switch action {
	case "add", "create":
		entry, err := store.Add(p.Slug, p.Title, p.Summary, p.Content)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Saved memory %q (%s). Index: %s", entry.Slug, entry.Title, store.IndexPath()), nil
	case "patch", "update":
		patch := automemory.Patch{}
		if present["title"] {
			patch.Title = &p.Title
		}
		if present["summary"] {
			patch.Summary = &p.Summary
		}
		if present["content"] {
			patch.Content = &p.Content
		}
		entry, err := store.Patch(p.Slug, patch)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Updated memory %q (%s).", entry.Slug, entry.Title), nil
	case "remove", "delete":
		if err := store.Remove(p.Slug); err != nil {
			return "", err
		}
		return fmt.Sprintf("Removed memory %q.", p.Slug), nil
	case "list", "":
		entries, err := store.List()
		if err != nil {
			return "", err
		}
		orphans, oerr := store.UnindexedTopicSlugs()
		if oerr != nil {
			// Surface the read failure without failing the whole list.
			orphans = nil
		}
		var b strings.Builder
		if len(entries) == 0 {
			fmt.Fprintf(&b, "No memory entries yet. Index: %s\nUse Memory add to store a topic.", store.IndexPath())
		} else {
			b.WriteString("Memory index entries (use get with a slug for the topic body):\n")
			for _, e := range entries {
				fmt.Fprintf(&b, "- %s: %s — %s\n", e.Slug, e.Title, e.Summary)
			}
		}
		switch {
		case oerr != nil:
			fmt.Fprintf(&b, "\nUnindexed topic files: cannot read topics directory: %v", oerr)
		case len(orphans) > 0:
			b.WriteString("\nUnindexed topic files (on disk but not in the index; use get with a slug to read one — add it to the index to adopt it):\n")
			for _, slug := range orphans {
				fmt.Fprintf(&b, "- %s (unindexed)\n", slug)
			}
		}
		return strings.TrimSpace(b.String()), nil
	case "get", "read":
		entry, body, err := store.Get(p.Slug)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("# %s (%s)\n\n%s", entry.Title, entry.Slug, body), nil
	default:
		return "", fmt.Errorf("unknown memory action %q (want add, patch, remove, list, or get)", p.Action)
	}
}
