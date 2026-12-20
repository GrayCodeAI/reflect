package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestRenderSessionText(t *testing.T) {
	dir := t.TempDir()
	// Write a session file into a custom store dir and render by --dir.
	sessDir := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hdr := map[string]any{"id": "r1", "model": "m", "provider": "p"}
	msg1 := map[string]any{"role": "user", "content": "hello"}
	msg2 := map[string]any{"role": "assistant", "content": "hi there", "tool_use": []map[string]any{{"id": "t1", "name": "read"}}}
	data, _ := json.Marshal(hdr)
	if err := os.WriteFile(filepath.Join(sessDir, "r1.jsonl"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	d1, _ := json.Marshal(msg1)
	d2, _ := json.Marshal(msg2)
	f, err := os.OpenFile(filepath.Join(sessDir, "r1.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(string(d1) + "\n" + string(d2) + "\n")
	_ = f.Close()

	renderDir = sessDir
	defer func() { renderDir = "" }()
	var out bytes.Buffer
	renderCmd.SetOut(&out)
	renderCmd.SetErr(&out)
	if err := runRender(renderCmd, []string{"r1"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte("hello")) || !bytes.Contains(out.Bytes(), []byte("hi there")) {
		t.Fatalf("render output missing messages: %q", out.String())
	}
	if bytes.Contains(out.Bytes(), []byte("tool_use")) {
		t.Fatal("tool use leaked without --tools")
	}
	renderToolUse = true
	defer func() { renderToolUse = false }()
	out.Reset()
	if err := runRender(renderCmd, []string{"r1"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte("tool_use")) {
		t.Fatalf("expected tool_use with --tools, got %q", out.String())
	}
}

func TestDebugBundleAndStats(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	outDir := t.TempDir()
	debugOut = outDir
	debugJSON = false
	defer func() { debugOut = ""; debugJSON = false }()
	var buf bytes.Buffer
	debugCmd.SetOut(&buf)
	debugCmd.SetErr(&buf)
	if err := writeDebugBundle(debugCmd); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("bundle entries = %v, %v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(outDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var bundle map[string]any
	if err := json.Unmarshal(data, &bundle); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "runtime", "memory", "daemon", "generated_at"} {
		if _, ok := bundle[k]; !ok {
			t.Fatalf("bundle missing %q", k)
		}
	}
	if err := printDebugStats(debugCmd); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("heap_alloc_bytes")) {
		t.Fatalf("stats output missing heap_alloc_bytes: %q", buf.String())
	}
}

func TestDebugMemoryStatsKeys(t *testing.T) {
	stats := debugMemoryStats()
	for _, k := range []string{"heap_alloc_bytes", "heap_sys_bytes", "num_gc", "num_goroutine", "go_version"} {
		if _, ok := stats[k]; !ok {
			t.Fatalf("memory stats missing %q", k)
		}
	}
}

func TestCompletionsShellValidation(t *testing.T) {
	var buf bytes.Buffer
	completionsCmd.SetOut(&buf)
	completionsCmd.SetErr(&buf)
	if err := completionsCmd.RunE(completionsCmd, []string{"badshell"}); err == nil {
		t.Fatal("expected error for unknown shell")
	}
	buf.Reset()
	if err := completionsCmd.RunE(completionsCmd, []string{"bash"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("bash completion for reflect")) {
		t.Fatalf("bash completion missing header: %q", buf.String()[:min(200, buf.Len())])
	}
}
