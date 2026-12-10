package cmd

import (
	"strings"
	"testing"
)

func TestConfirmSkillSave(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"y\n", true},
		{"yes\n", true},
		{"YES\n", true},
		{"\n", false},
		{"n\n", false},
		{"", false}, // EOF fails closed
	}
	for _, tc := range cases {
		var out strings.Builder
		if got := confirmSkillSave(strings.NewReader(tc.input), &out, "demo"); got != tc.want {
			t.Errorf("confirmSkillSave(%q) = %v, want %v", tc.input, got, tc.want)
		}
		if !strings.Contains(out.String(), "demo") {
			t.Errorf("prompt should name the skill, got %q", out.String())
		}
	}
}
