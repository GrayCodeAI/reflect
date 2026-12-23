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

func TestRunDeduplicatesAndSorts(t *testing.T) {
	concerns := []Concern{{Name: "security", Prompt: "security"}, {Name: "bugs", Prompt: "bugs"}}
	findings, report, err := Run(context.Background(), []string{"a.go"}, concerns, func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "security") {
			return `[{"file":"a.go","line":2,"severity":"low","message":"same"}]`, nil
		}
		return `[{"file":"a.go","line":1,"severity":"critical","message":"critical"},{"file":"a.go","line":2,"severity":"low","message":"same"}]`, nil
	})
	if err != nil || len(findings) != 2 || findings[0].Severity != "critical" || !strings.Contains(report, "2 issue(s) total") {
		t.Fatalf("findings=%#v report=%q err=%v", findings, report, err)
	}
}

// A review that could not run used to read "No issues found."
func TestRunNamesWhatItCouldNotReview(t *testing.T) {
	concerns := []Concern{{Name: "security", Prompt: "security"}, {Name: "bugs", Prompt: "bugs"}, {Name: "style", Prompt: "style"}}
	findings, report, err := Run(context.Background(), []string{"a.go"}, concerns, func(_ context.Context, prompt string) (string, error) {
		switch {
		case strings.HasPrefix(prompt, "security"):
			return "", errors.New("no route to the model")
		case strings.HasPrefix(prompt, "bugs"):
			return " ", nil
		}
		return `[{"file":"a.go","line":2,"severity":"low","message":"found"}]`, nil
	})
	if len(findings) != 1 {
		t.Errorf("findings = %+v, want the one of the concern that worked", findings)
	}
	for _, want := range []string{"security: no route to the model", "bugs: the model gave an empty answer"} {
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(report, want) {
			t.Errorf("err = %v, report = %q; want %q in both", err, report, want)
		}
	}
}
