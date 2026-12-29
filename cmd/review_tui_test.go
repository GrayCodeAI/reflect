package cmd

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
)

func TestReviewTUIShowsLoadFailureAndRecoversOnRefresh(t *testing.T) {
	m := reviewTUIModel{width: 100, height: 22, cursor: 4, expanded: true}
	next, _ := m.Update(reviewsLoadError{errors.New("database unavailable")})
	if text := next.View().Content; !strings.Contains(text, "database unavailable") || strings.Contains(text, "No reviews yet") {
		t.Fatalf("misleading empty state: %q", text)
	}
	next, _ = next.Update(reviewsLoadedMsg{&ReviewRecord{SHA: "abc", Status: ReviewStatusFailed}})
	text := next.View().Content
	if !strings.Contains(text, "abc") || !strings.Contains(text, "Review failed") || strings.Contains(text, "database unavailable") {
		t.Fatalf("unexpected detail after reload: %q", text)
	}
}

func TestReviewTUIFixHintOnlyForCompleteOpenFindings(t *testing.T) {
	for _, status := range []ReviewStatus{ReviewStatusOpen, ReviewStatusFailed, ReviewStatusClosed} {
		r := &ReviewRecord{ID: 17, SHA: "abc12345", Status: status, Findings: []reviewcontracts.Finding{{File: "a.go", Message: "rename"}}}
		m := reviewTUIModel{width: 100, height: 22, reviews: []*ReviewRecord{r}}
		next, command := m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
		if command != nil {
			t.Fatal("requesting the command should leave the queue open")
		}
		if text := next.View().Content; strings.Contains(text, "reflect review fix 17 --worktree") != (status == ReviewStatusOpen) {
			t.Fatalf("unexpected command for %s: %q", status, text)
		}
	}
}
