package mention

import (
	"testing"
)

func TestParseMentions_NoMentions(t *testing.T) {
	result := ParseMentions("just a normal prompt", "/project")
	if result.CleanInput != "just a normal prompt" {
		t.Errorf("unexpected clean input: %q", result.CleanInput)
	}
	if len(result.MentionedFiles) != 0 {
		t.Errorf("expected no mentioned files, got %d", len(result.MentionedFiles))
	}
}

func TestParseMentions_SingleMention(t *testing.T) {
	result := ParseMentions("fix the bug in @src/main.go", "/project")
	if len(result.RawMentions) != 1 {
		t.Fatalf("expected 1 mention, got %d", len(result.RawMentions))
	}
	if result.RawMentions[0] != "src/main.go" {
		t.Errorf("expected 'src/main.go', got %q", result.RawMentions[0])
	}
	if result.CleanInput != "fix the bug in" {
		t.Errorf("unexpected clean input: %q", result.CleanInput)
	}
}

func TestParseMentions_MultipleMentions(t *testing.T) {
	result := ParseMentions("compare @file1.go and @pkg/file2.go", "/project")
	if len(result.RawMentions) != 2 {
		t.Fatalf("expected 2 mentions, got %d", len(result.RawMentions))
	}
	if result.RawMentions[0] != "file1.go" {
		t.Errorf("first mention: expected 'file1.go', got %q", result.RawMentions[0])
	}
	if result.RawMentions[1] != "pkg/file2.go" {
		t.Errorf("second mention: expected 'pkg/file2.go', got %q", result.RawMentions[1])
	}
}

func TestParseMentions_QuotedPaths(t *testing.T) {
	result := ParseMentions(`check @"path with spaces/file.go" please`, "/project")
	if len(result.RawMentions) != 1 {
		t.Fatalf("expected 1 mention, got %d", len(result.RawMentions))
	}
	if result.RawMentions[0] != "path with spaces/file.go" {
		t.Errorf("expected quoted path, got %q", result.RawMentions[0])
	}
}
