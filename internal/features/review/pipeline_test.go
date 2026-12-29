package review

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseFindingsJSONAndFallback(t *testing.T) {
	got := ParseFindings("prefix [{\"file\":\"a.go\",\"line\":3,\"severity\":\"high\",\"message\":\"bug\",\"fix\":\"fix it\"}] suffix", "bugs")
	if len(got) != 1 || got[0].File != "a.go" || got[0].Concern != "bugs" {
		t.Fatalf("JSON findings = %#v", got)
	}
	got = ParseFindings("The code has an issue", "style")
	if len(got) != 1 || got[0].Severity != "medium" {
		t.Fatalf("fallback findings = %#v", got)
	}
}

func TestRunIncompleteChecksNeverReportClean(t *testing.T) {
	for _, tt := range []struct {
		name, answer string
		err          error
	}{
		{"timeout", "", context.DeadlineExceeded},
		{"provider", "", errors.New("private backend details")},
		{"empty", "  ", nil},
		{"invalid JSON", "[", nil},
		{"empty object", "[{}]", nil},
		{"null", "null", nil},
		{"embedded array", "could not finish []", nil},
		{"unknown severity", `[{"file":"a","message":"finding","severity":"other"}]`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, report := Run(t.Context(), []string{"input"}, []Concern{{Name: "bugs"}}, func(context.Context, string) (string, error) {
				return tt.answer, tt.err
			})
			if !strings.Contains(report, "incomplete") || !strings.Contains(report, "bugs") ||
				strings.Contains(report, "No issues found") || strings.Contains(report, "private backend details") {
				t.Fatalf("unexpected report %q", report)
			}
		})
	}
}

func TestRunKeepsFindingsWhenAnotherCheckFails(t *testing.T) {
	checks := []Concern{{Name: "style", Prompt: "formatting"}, {Name: "bugs", Prompt: "logic"}}
	got, report := Run(t.Context(), []string{"input"}, checks, func(_ context.Context, prompt string) (string, error) {
		if strings.HasPrefix(prompt, "formatting") {
			return `[{"file":"main.go","line":1,"severity":"low","message":"format this"}]`, nil
		}
		return "", context.DeadlineExceeded
	})
	if len(got) != 1 || !strings.Contains(report, "incomplete") || !strings.Contains(report, "format this") {
		t.Fatalf("findings=%v report=%q", got, report)
	}
}

func TestRunDeduplicatesAndSorts(t *testing.T) {
	concerns := []Concern{{Name: "security", Prompt: "security"}, {Name: "bugs", Prompt: "bugs"}}
	findings, report := Run(context.Background(), []string{"a.go"}, concerns, func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "security") {
			return `[{"file":"a.go","line":2,"severity":"low","message":"same"}]`, nil
		}
		return `[{"file":"a.go","line":1,"severity":"critical","message":"critical"},{"file":"a.go","line":2,"severity":"low","message":"same"}]`, nil
	})
	if len(findings) != 2 || findings[0].Severity != "critical" || !strings.Contains(report, "2 issue(s) total") {
		t.Fatalf("findings=%#v report=%q", findings, report)
	}
}

func TestRunCheckedCancelDuringCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, report, err := RunChecked(ctx, []string{"input"}, []Concern{{Name: "style"}}, func(context.Context, string) (string, error) {
		cancel()
		return "[]", nil
	})
	if !errors.Is(err, context.Canceled) || !strings.Contains(report, "incomplete") || strings.Contains(report, "No issues found") {
		t.Fatalf("report=%q err=%v", report, err)
	}
}

func TestRunCheckedKeepsHighestSeverityDuplicate(t *testing.T) {
	concerns := []Concern{{Name: "style", Prompt: "formatting"}, {Name: "correctness", Prompt: "logic"}}
	got, _, err := RunChecked(t.Context(), []string{"input"}, concerns, func(_ context.Context, prompt string) (string, error) {
		if strings.HasPrefix(prompt, "formatting") {
			return `[{"file":"a.go","line":5,"message":"same","severity":"low"}]`, nil
		}
		return `[{"file":"a.go","line":5,"message":"same","severity":"high"}]`, nil
	})
	if err != nil || len(got) != 1 || got[0].Concern != "correctness" || got[0].Severity != "high" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
