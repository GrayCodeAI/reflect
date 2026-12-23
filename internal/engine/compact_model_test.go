package engine

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/catalogtest"
)

func TestCompactModelIgnoresUnknownPrices(t *testing.T) {
	catalogtest.ForgetPrices(t, "opencodego/glm-5")
	s := NewSessionWithClient(NewMockClientForTest(), "opencodego", "opencodego/glm-5.1", "", nil, false)
	if got, want := s.compactModel(), "qwen3.5-plus"; got != want {
		t.Errorf("summaries go to %q, want the cheapest model with a known price, %q", got, want)
	}
}
