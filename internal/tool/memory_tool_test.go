package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/automemory"
)

func enabledMemoryTool(t *testing.T) MemoryTool {
	t.Helper()
	return MemoryTool{Dir: t.TempDir(), EnabledFn: func() bool { return true }}
}

func execMemory(t *testing.T, tool MemoryTool, input string) (string, error) {
	t.Helper()
	return tool.Execute(context.Background(), json.RawMessage(input))
}

func TestMemoryToolCRUD(t *testing.T) {
	tool := enabledMemoryTool(t)

	out, err := execMemory(t, tool, `{"action":"add","slug":"deploy-notes","title":"Deploy Notes","summary":"Staging deploy needs VPN","content":"Run staging deploy only over VPN."}`)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if !strings.Contains(out, "deploy-notes") {
		t.Fatalf("add output = %q", out)
	}

	out, err = execMemory(t, tool, `{"action":"list"}`)
	if err != nil || !strings.Contains(out, "deploy-notes") || !strings.Contains(out, "Staging deploy needs VPN") {
		t.Fatalf("list = %q err=%v", out, err)
	}

	out, err = execMemory(t, tool, `{"action":"get","slug":"deploy-notes"}`)
	if err != nil || !strings.Contains(out, "Run staging deploy only over VPN.") {
		t.Fatalf("get = %q err=%v", out, err)
	}

	out, err = execMemory(t, tool, `{"action":"patch","slug":"deploy-notes","summary":"Staging deploy needs VPN v2"}`)
	if err != nil || !strings.Contains(out, "Updated memory") {
		t.Fatalf("patch = %q err=%v", out, err)
	}

	// Content untouched by a summary-only patch.
	out, err = execMemory(t, tool, `{"action":"get","slug":"deploy-notes"}`)
	if err != nil || !strings.Contains(out, "Run staging deploy only over VPN.") {
		t.Fatalf("get after patch = %q err=%v", out, err)
	}

	out, err = execMemory(t, tool, `{"action":"remove","slug":"deploy-notes"}`)
	if err != nil || !strings.Contains(out, "Removed memory") {
		t.Fatalf("remove = %q err=%v", out, err)
	}
	if _, err := execMemory(t, tool, `{"action":"get","slug":"deploy-notes"}`); err == nil {
		t.Fatal("expected error getting removed entry")
	}
}

func TestMemoryToolListShowsUnindexedOrphan(t *testing.T) {
	tool := enabledMemoryTool(t)
	store := automemory.NewStore(tool.Dir)
	if _, err := store.Add("indexed-one", "Indexed", "in the index", "body"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	orphanPath := store.TopicPath("hand-made")
	if err := os.MkdirAll(filepath.Dir(orphanPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanPath, []byte("# Hand Made\n\norphan body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := execMemory(t, tool, `{"action":"list"}`)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out, "indexed-one") {
		t.Fatalf("list should show indexed entry:\n%s", out)
	}
	if !strings.Contains(out, "hand-made") || !strings.Contains(out, "(unindexed)") {
		t.Fatalf("list should show orphan marked unindexed:\n%s", out)
	}
}

func TestMemoryToolOverflowSurfacesExplicitError(t *testing.T) {
	// Store budgets are the package defaults; a summary near the cap
	// plus many entries eventually overflows, but the direct contract
	// is: an over-budget write returns an error mentioning consolidation
	// instead of silently evicting. Use the smallest reliable trigger:
	// repeated adds with max-length summaries exceed 1024 tokens.
	tool := enabledMemoryTool(t)
	longSummary := strings.Repeat("word ", 55) // 275 chars, under the 280 cap
	summaryJSON, _ := json.Marshal(longSummary)
	added := 0
	var lastErr error
	for i := 0; i < 40; i++ {
		slug := "topic-" + string(rune('a'+i/26)) + "-" + string(rune('a'+i%26))
		input := `{"action":"add","slug":` + jsonString(slug) + `,"title":"T","summary":` + string(summaryJSON) + `,"content":"body"}`
		if _, err := execMemory(t, tool, input); err != nil {
			lastErr = err
			break
		}
		added++
	}
	if lastErr == nil {
		t.Fatalf("expected overflow error after many adds, added=%d", added)
	}
	if !strings.Contains(lastErr.Error(), "overflow") || !strings.Contains(lastErr.Error(), "consolidate") {
		t.Fatalf("overflow error = %v, want explicit consolidation message", lastErr)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestMemoryToolDisabledFailsClosed(t *testing.T) {
	tool := MemoryTool{Dir: t.TempDir(), EnabledFn: func() bool { return false }}
	if tool.EnabledForCatalog() {
		t.Fatal("disabled tool must report not enabled for catalog")
	}
	if _, err := execMemory(t, tool, `{"action":"list"}`); err == nil {
		t.Fatal("disabled memory tool must fail closed on Execute")
	}
}

func TestMemoryToolUnknownAction(t *testing.T) {
	tool := enabledMemoryTool(t)
	if _, err := execMemory(t, tool, `{"action":"bogus"}`); err == nil {
		t.Fatal("expected unknown action error")
	}
}

func TestMemoryToolSchemaProvider(t *testing.T) {
	schema := MemoryTool{}.Schema()
	props := schema.ToJSONSchema()["properties"].(map[string]any)
	for _, key := range []string{"action", "slug", "title", "summary", "content"} {
		if _, ok := props[key]; !ok {
			t.Errorf("Memory schema missing %q (have %v)", key, props)
		}
	}
}
