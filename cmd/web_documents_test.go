package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/document"
)

func TestBrowserDocumentProfileSelectsNativeRenderer(t *testing.T) {
	config := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", config)
	t.Setenv("REFLECT_PROFILE", "default")
	prev := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(prev) })
	base, err := resolveHarnessPlan()
	if err != nil {
		t.Fatal(err)
	}
	if base.Choice("document.preview") != "document.local" {
		t.Fatal(base.Choice("document.preview"))
	}
	dir := filepath.Join(config, "harness")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(binding string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "patch.json"), []byte(`{"plugins":[`+binding+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	impl := engine.HarnessPlugin{Name: "test.document", Document: func(_ context.Context, format string, data []byte) (document.View, error) {
		return document.View{Text: format + "/" + string(data)}, nil
	}}
	err = withNativeHarness([]engine.HarnessPlugin{impl}, func() error {
		write(`{"id":"document.preview","plugin":"test.document"}`)
		plan, err := resolveHarnessPlan()
		if err != nil {
			return err
		}
		mountedHarness.Store(&plan)
		render := browserDocumentProvider()
		if render == nil {
			t.Fatal("custom document provider absent")
		}
		view, err := render(t.Context(), "text", []byte("sample"))
		if err != nil || view.Text != "text/sample" {
			t.Fatal(view, err)
		}
		write(`{"id":"document.preview","enabled":false}`)
		plan, err = resolveHarnessPlan()
		if err != nil {
			return err
		}
		mountedHarness.Store(&plan)
		if browserDocumentProvider() != nil {
			t.Fatal("disabled document provider exposed")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
