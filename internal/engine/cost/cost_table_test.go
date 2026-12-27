package cost

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/catalogtest"
	"github.com/GrayCodeAI/reflect/internal/provider/routing"
)

func TestRegisterLivePricing_OverridesCatalog(t *testing.T) {
	RegisterLivePricing("mimo-v2.5-pro", 0.42, 1.7)
	in, out := ModelPricing("mimo-v2.5-pro")
	if in != 0.42 || out != 1.7 {
		t.Fatalf("ModelPricing = (%f, %f), want (0.42, 1.7)", in, out)
	}
}

// A guessed price must not be shown as what something cost.
func TestCostTellsWhenAPriceIsMissing(t *testing.T) {
	RegisterLivePricing("listed", 1, 2)
	RegisterLivePricing("free", 0, 0)
	for model, known := range map[string]bool{"listed": true, "free": true, "a-model-nobody-lists": false} {
		if PriceKnown(model) != known {
			t.Errorf("PriceKnown(%q) = %v", model, !known)
		}
	}
	var c Cost
	c.AddForModel("listed", 1_000_000, 0)
	c.AddForModel("free", 1_000_000, 0)
	if got := c.Snapshot(); got.Unpriced || got.TotalCostUSD != 1 {
		t.Fatalf("listed prices only: %+v", got)
	}
	c.AddForModel("a-model-nobody-lists", 1, 0)
	c.AddForModel("listed", 1, 0)
	if !c.Snapshot().Unpriced {
		t.Fatal("the missing price was forgotten")
	}
}

// Counting an unknown price as zero would let a run pass any budget.
func TestModelPricing_UnknownPriceIsNotFree(t *testing.T) {
	catalogtest.ForgetPrices(t, "zai/glm-4.6")
	if _, ok := routing.Find("zai/glm-4.6"); !ok {
		t.Fatal("the model is not in the catalog")
	}
	if in, out := ModelPricing("zai/glm-4.6"); in <= 0 || out <= 0 {
		t.Errorf("unknown price counted as $%v in, $%v out", in, out)
	}
	if in, out := ModelPricing("openai/gpt-4o"); in != 5 || out != 15 {
		t.Errorf("known price = $%v in, $%v out, want $5 and $15", in, out)
	}
}
