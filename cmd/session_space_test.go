package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
)

func TestValidateExecSpace(t *testing.T) {
	if err := validateExecSpace("", 0); err != nil {
		t.Errorf("empty space must be allowed: %v", err)
	}
	if err := validateExecSpace("work", 0); err != nil {
		t.Errorf("valid space rejected: %v", err)
	}
	for _, bad := range []string{"has space", "-leading", "a/b", strings.Repeat("x", 33)} {
		if err := validateExecSpace(bad, 0); err == nil {
			t.Errorf("space %q must be rejected", bad)
		}
	}
	if err := validateExecSpace("work", 3); err == nil {
		t.Error("space with --fanout must be rejected")
	}
}

func TestApplyExecSpace(t *testing.T) {
	rec := &session.Session{ID: "s1", Space: "old-group"}
	applyExecSpace(rec, "")
	if rec.Space != "old-group" {
		t.Errorf("empty --space must keep existing group, got %q", rec.Space)
	}
	applyExecSpace(rec, "new-group")
	if rec.Space != "new-group" {
		t.Errorf("Space = %q, want new-group", rec.Space)
	}
	applyExecSpace(nil, "x") // must not panic
}

func TestFormatSessionEntryShowsSpaceOnlyWhenSet(t *testing.T) {
	base := session.Entry{ID: "abcdef123456", Preview: "hello", UpdatedAt: time.Now()}
	withSpace := base
	withSpace.Space = "work"

	got := formatSessionEntry(withSpace, "", 80)
	if !strings.Contains(got, "[work]") {
		t.Errorf("grouped entry must show [work]:\n%s", got)
	}
	gotPlain := formatSessionEntry(base, "", 80)
	if strings.Contains(gotPlain, "[work]") {
		t.Errorf("ungrouped entry must render without a space label:\n%s", gotPlain)
	}
}
