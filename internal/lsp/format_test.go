package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatOnEditEnabledDefaultOff(t *testing.T) {
	for _, val := range []string{"", "0", "false", "no", "off", "2"} {
		v := val
		if FormatOnEditEnabled(func(string) string { return v }) {
			t.Errorf("value %q must be disabled", val)
		}
	}
	for _, val := range []string{"1", "true", "TRUE", "yes", "on", " On "} {
		v := val
		if !FormatOnEditEnabled(func(string) string { return v }) {
			t.Errorf("value %q must be enabled", val)
		}
	}
	if FormatOnEditEnabled(nil) {
		t.Error("nil getenv must be disabled")
	}
}

func TestApplyTextEdits(t *testing.T) {
	content := "package main\n\nfunc  f() {}\n"
	edits := []TextEdit{{
		Range:   Range{Start: Position{Line: 2, Character: 4}, End: Position{Line: 2, Character: 6}},
		NewText: " ",
	}}
	out, err := ApplyTextEdits(content, edits)
	if err != nil {
		t.Fatal(err)
	}
	if want := "package main\n\nfunc f() {}\n"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestApplyTextEditsMultipleReverseOrder(t *testing.T) {
	content := "a b c\n"
	edits := []TextEdit{
		{Range: Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 1}}, NewText: "x"},
		{Range: Range{Start: Position{Line: 0, Character: 4}, End: Position{Line: 0, Character: 5}}, NewText: "z"},
	}
	out, err := ApplyTextEdits(content, edits)
	if err != nil {
		t.Fatal(err)
	}
	if out != "x b z\n" {
		t.Errorf("got %q, want %q", out, "x b z\n")
	}
}

func TestApplyTextEditsOutOfRangeRejected(t *testing.T) {
	_, err := ApplyTextEdits("hi\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 9, Character: 0}, End: Position{Line: 9, Character: 1}},
		NewText: "x",
	}})
	if err == nil {
		t.Fatal("expected out-of-range rejection")
	}
}

func TestApplyTextEditsCRLFPreserved(t *testing.T) {
	out, err := ApplyTextEdits("a\r\nb\r\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 1, Character: 0}, End: Position{Line: 1, Character: 1}},
		NewText: "B",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "a\r\nB\r\n" {
		t.Errorf("got %q, want CRLF preserved", out)
	}
}

func TestFormatFileUnknownExtensionIsNoop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.zzzunknown")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(&LSPConfig{Servers: map[string]ServerConfig{
		"go": {Command: "gopls", Extensions: []string{".go"}},
	}})
	defer func() { _ = m.Close() }()
	changed, err := m.FormatFile(context.Background(), path)
	if err != nil {
		t.Fatalf("unknown extension must be a silent no-op, got %v", err)
	}
	if changed {
		t.Error("unknown extension must not report a change")
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "hello") {
		t.Errorf("file must be untouched, got %q", data)
	}
}

func TestFormatFileCancelledContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(&LSPConfig{Servers: map[string]ServerConfig{
		"go": {Command: "gopls", Extensions: []string{".go"}},
	}})
	defer func() { _ = m.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.FormatFile(ctx, path); err == nil {
		t.Fatal("cancelled context must error so the caller can warn (failure is non-fatal there)")
	}
}
