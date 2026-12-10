package cmd

import (
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

func TestAutonomyTierDescriptions_PlainLanguage(t *testing.T) {
	cases := []struct {
		level safety.AutonomyLevel
		need  []string
	}{
		{safety.AutonomyManual, []string{"Prompts for permission on every tool call"}},
		{safety.AutonomySemiAuto, []string{"auto-approve", "risky actions ask"}},
		{safety.AutonomyYOLO, []string{"Minimal prompts", "highest-risk"}},
	}
	for _, tc := range cases {
		desc := autonomyTierDescription(tc.level)
		for _, fragment := range tc.need {
			if !strings.Contains(desc, fragment) {
				t.Fatalf("level %v description %q missing %q", tc.level, desc, fragment)
			}
		}
	}
}

func TestFormatAutonomyTierMessage_NoArrowJargon(t *testing.T) {
	msg := formatAutonomyTierMessage(safety.AutonomySemiAuto)
	if strings.Contains(msg, "→") {
		t.Fatalf("expected no arrow jargon, got %q", msg)
	}
	if len(msg) > 160 {
		t.Fatalf("message too long (%d chars): %q", len(msg), msg)
	}
	if !strings.Contains(msg, "Semi-auto") {
		t.Fatalf("expected tier name in message, got %q", msg)
	}
}
