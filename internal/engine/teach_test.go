package engine

import (
	"strings"
	"testing"
)

func TestTeachPromptAugment_Depths(t *testing.T) {
	tests := []struct {
		depth    int
		contains string
	}{
		{1, "one sentence"},
		{2, "what you're doing and why"},
		{3, "reasoning process"},
	}
	for _, tt := range tests {
		result := TeachPromptAugment(tt.depth)
		if !strings.Contains(result, tt.contains) {
			t.Errorf("TeachPromptAugment(%d) = %q, expected to contain %q", tt.depth, result, tt.contains)
		}
	}
}
