package cost

import (
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/provider/routing"
)

// Tier-based default pricing when catalog data is unavailable.
var tierDefaults = map[routing.CostTier][2]float64{
	routing.CostTierCheap:     {0.15, 0.60},
	routing.CostTierMid:       {3.0, 15.0},
	routing.CostTierExpensive: {15.0, 75.0},
}

var livePricing sync.Map // model id -> [2]float64{input per 1M, output per 1M}

// RegisterLivePricing records per-million token rates from a live catalog fetch.
// Overrides compiled-catalog defaults for footer cost and pre-request estimates.
func RegisterLivePricing(model string, inputPerM, outputPerM float64) {
	model = strings.TrimSpace(model)
	if model == "" || inputPerM < 0 || outputPerM < 0 {
		return
	}
	livePricing.Store(model, [2]float64{inputPerM, outputPerM})
}

// ModelPricing returns a model's rates per million tokens. Without a listed
// price they are a guess, or zero; see PriceKnown.
func ModelPricing(modelName string) (inputPricePerM, outputPricePerM float64) {
	inputPricePerM, outputPricePerM, _ = pricing(modelName)
	return inputPricePerM, outputPricePerM
}

// PriceKnown reports whether the catalog or the provider lists a price for
// the model, which can be zero.
func PriceKnown(modelName string) bool {
	_, _, known := pricing(modelName)
	return known
}

func pricing(modelName string) (inputPricePerM, outputPricePerM float64, known bool) {
	modelName = strings.TrimSpace(modelName)
	if v, ok := livePricing.Load(modelName); ok {
		if p, ok := v.([2]float64); ok {
			return p[0], p[1], true
		}
	}
	info, ok := routing.Find(modelName)
	if ok && info.PriceKnown {
		return info.InputPrice, info.OutputPrice, true
	}
	// Fall back to tier-based defaults so routing decisions still produce
	// meaningful cost estimates even when the catalog lacks pricing data.
	tier := routing.CostTierOf(modelName)
	if d, ok := tierDefaults[tier]; ok {
		return d[0], d[1], false
	}
	return 3.0, 15.0, false
}

// cacheReadRates are the Claude models that read from the prompt cache for less
// than a tenth of the input price.
// See https://platform.claude.com/docs/en/about-claude/pricing#prompt-caching.
var cacheReadRates = map[string]float64{
	"fable-5-1": 0.025, "mythos-5-1": 0.025, "fable-5-2": 0.025, "mythos-5-2": 0.025,
	"opus-5-5": 0.05, "sonnet-5-5": 0.05, "opus-5-6": 0.05, "sonnet-5-6": 0.05,
}

// cacheRates returns what a token costs that comes from the prompt cache, and
// one that is stored there for five minutes, relative to other input. The
// catalog has no such prices, so cached input of other models counts in full:
// a limit on the cost must not be passed.
func cacheRates(modelName string) (read, write float64) {
	name := strings.ReplaceAll(strings.ToLower(modelName), ".", "-")
	if !strings.Contains(name, "claude") {
		return 1, 1
	}
	for model, rate := range cacheReadRates {
		if strings.Contains(name, model) {
			return rate, 1.25
		}
	}
	return 0.1, 1.25
}
