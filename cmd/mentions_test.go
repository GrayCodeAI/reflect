package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/mention"
)

func TestHandleMentions_BlocksSensitivePaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sensitive := filepath.Join(dir, ".env")
	if err := os.WriteFile(sensitive, []byte("SECRET=top-secret"), 0o600); err != nil {
		t.Fatalf("write sensitive file: %v", err)
	}

	m := &chatModel{session: &engine.Session{}}
	got := m.handleMentions(`explain @"` + sensitive + `" please`)

	if strings.Contains(got, sensitive) {
		t.Fatalf("cleaned input still contains mention: %q", got)
	}
	if len(m.messages) != 1 {
		t.Fatalf("expected 1 UI message, got %d", len(m.messages))
	}
	if m.messages[0].role != "error" {
		t.Fatalf("expected error message, got role %q", m.messages[0].role)
	}
	if !strings.Contains(m.messages[0].content, "refused to read") {
		t.Fatalf("expected refusal message, got %q", m.messages[0].content)
	}
	if !strings.Contains(m.messages[0].content, ".env") {
		t.Fatalf("expected blocked path detail, got %q", m.messages[0].content)
	}
}

func writeMentionFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestExpandFileMentionWholeAndRange(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&sb, "line%d\n", i)
	}
	dir := writeMentionFixture(t, map[string]string{"f.txt": sb.String()})

	whole, err := expandFileMention("f.txt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(whole, "line1") || !strings.Contains(whole, "line30") {
		t.Errorf("whole file expansion missing content:\n%.200s", whole)
	}

	ranged, err := expandFileMention("f.txt:5-7", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ranged, "5 | line5") || !strings.Contains(ranged, "7 | line7") || strings.Contains(ranged, "8 |") {
		t.Errorf("range expansion wrong:\n%s", ranged)
	}
	if !strings.Contains(ranged, "(lines 5-7)") {
		t.Errorf("range header missing:\n%s", ranged)
	}
}

func TestExpandFileMentionMissing(t *testing.T) {
	dir := writeMentionFixture(t, map[string]string{"a.txt": "hi\n"})
	if _, err := expandFileMention("nope.txt", dir); err == nil || !strings.Contains(err.Error(), "could not read") {
		t.Errorf("missing file err = %v", err)
	}
}

func TestExpandFileMentionCaps(t *testing.T) {
	// Line cap: 2000-line file expands to at most the line cap + framing.
	var sb strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&sb, "l%d\n", i)
	}
	dir := writeMentionFixture(t, map[string]string{"big.txt": sb.String()})
	out, err := expandFileMention("big.txt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "\nl"); n > maxMentionLines+2 {
		t.Errorf("line cap exceeded: %d lines", n)
	}
	if !strings.Contains(out, "truncated") {
		t.Error("expected truncation note")
	}

	// Byte cap: one giant line is cut at the byte cap.
	dir2 := writeMentionFixture(t, map[string]string{"wide.txt": strings.Repeat("x", 80_000) + "\n"})
	out, err = expandFileMention("wide.txt", dir2)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxMentionBytes+4096 {
		t.Errorf("byte cap exceeded: %d bytes", len(out))
	}
}

func TestExpandSymbolMention(t *testing.T) {
	dir := writeMentionFixture(t, map[string]string{
		"hub/hub.go": "package hub\n\nfunc Connect() {}\nfunc disconnect() {}\n",
	})
	out, err := expandSymbolMention(context.Background(), "Connect", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Symbol: Connect") || !strings.Contains(out, "hub/hub.go:3") || !strings.Contains(out, "Connect()") {
		t.Errorf("symbol expansion:\n%s", out)
	}
	if _, err := expandSymbolMention(context.Background(), "NoSuchSymbol", dir); err == nil {
		t.Error("unknown symbol should error")
	}
}

func TestExpandDiffMentionStubbed(t *testing.T) {
	old := mentionGitDiff
	mentionGitDiff = func(_ context.Context, cwd, base string) (string, error) {
		if base != "main" {
			return "", fmt.Errorf("unexpected base %q", base)
		}
		return "+added line\n", nil
	}
	t.Cleanup(func() { mentionGitDiff = old })

	out, err := expandDiffMention(context.Background(), "main", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Diff (against main)") || !strings.Contains(out, "+added line") {
		t.Errorf("diff expansion:\n%s", out)
	}
	if _, err := expandDiffMention(context.Background(), "bad;rm", t.TempDir()); err == nil {
		t.Error("invalid diff base should be refused")
	}
}

func TestExpandURLMentionStubbed(t *testing.T) {
	oldFetch, oldValidate := mentionWebFetch, mentionValidateURL
	mentionWebFetch = func(_ context.Context, url string) (string, error) {
		return "fetched:" + url, nil
	}
	mentionValidateURL = func(_ context.Context, raw string) (string, string, error) {
		return raw, "example.com", nil
	}
	t.Cleanup(func() { mentionWebFetch, mentionValidateURL = oldFetch, oldValidate })

	out, err := expandURLMention(context.Background(), "https://example.com/page")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "URL: https://example.com/page") || !strings.Contains(out, "fetched:https://example.com/page") {
		t.Errorf("url expansion:\n%s", out)
	}
}

func TestExpandURLMentionRefusedByValidator(t *testing.T) {
	oldFetch, oldValidate := mentionWebFetch, mentionValidateURL
	mentionWebFetch = func(_ context.Context, url string) (string, error) {
		t.Fatal("fetch must not run when validation refuses")
		return "", nil
	}
	mentionValidateURL = func(_ context.Context, raw string) (string, string, error) {
		return "", "", fmt.Errorf("private address")
	}
	t.Cleanup(func() { mentionWebFetch, mentionValidateURL = oldFetch, oldValidate })

	if _, err := expandURLMention(context.Background(), "http://127.0.0.1/admin"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("refused url err = %v", err)
	}
}

func TestHandleMentionsTypedFileIntegration(t *testing.T) {
	dir := writeMentionFixture(t, map[string]string{
		"main.go": "package main\n\nfunc main() {}\n",
	})
	t.Chdir(dir)
	m := &chatModel{session: &engine.Session{}}
	got := m.handleMentions("explain @file:main.go please")
	if strings.Join(strings.Fields(got), " ") != "explain please" {
		t.Fatalf("clean input = %q", got)
	}
	found := false
	for _, msg := range m.messages {
		if strings.Contains(msg.content, "mention(s) to context") {
			found = true
		}
		if msg.role == "error" {
			t.Fatalf("unexpected error notice: %q", msg.content)
		}
	}
	if !found {
		t.Fatalf("expectedAdded notice, messages=%+v", m.messages)
	}
}

func TestHandleMentionsMissingFileNotice(t *testing.T) {
	t.Chdir(writeMentionFixture(t, map[string]string{"a.txt": "hi\n"}))
	m := &chatModel{session: &engine.Session{}}
	got := m.handleMentions("see @file:nope.txt now")
	if strings.Contains(got, "@file") {
		t.Fatalf("mention token should be stripped even on failure: %q", got)
	}
	if len(m.messages) != 1 || m.messages[0].role != "error" || !strings.Contains(m.messages[0].content, "could not read") {
		t.Fatalf("expected error notice, messages=%+v", m.messages)
	}
	_ = mention.KindFile
}

// The mention byte cap must not tear a multi-byte rune straddling it.
func TestCapMentionContentAstralCutStaysValidUTF8(t *testing.T) {
	content := strings.Repeat("a", maxMentionBytes-1) + "\U0001F680" + strings.Repeat("b", 100)
	got, truncated := capMentionContent(content)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if !utf8.ValidString(got) {
		t.Fatalf("capped content is not valid UTF-8 (len=%d)", len(got))
	}
	if len(got) > maxMentionBytes {
		t.Fatalf("capped content exceeds cap: %d > %d", len(got), maxMentionBytes)
	}
}
