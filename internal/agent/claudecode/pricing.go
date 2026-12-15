package claudecode

import "strings"

// ModelPricing is the USD price per million tokens for one model. Claude Code
// falls back to its default model rates for model IDs it does not recognize
// (for example DeepSeek models behind an Anthropic-compatible gateway), so
// workbench can price modelUsage itself when the real rates are configured.
type ModelPricing struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

func (p ModelPricing) cost(mu modelUsage) float64 {
	amount := float64(mu.InputTokens)*p.Input +
		float64(mu.OutputTokens)*p.Output +
		float64(mu.CacheReadInputTokens)*p.CacheRead +
		float64(mu.CacheCreationInputTokens)*p.CacheWrite
	return amount / 1_000_000
}

func normalizePricing(in map[string]ModelPricing) map[string]ModelPricing {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]ModelPricing, len(in))
	for model, price := range in {
		key := strings.ToLower(strings.TrimSpace(model))
		if key == "" {
			continue
		}
		out[key] = price
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func lookupPricing(pricing map[string]ModelPricing, model string, mu modelUsage) (ModelPricing, bool) {
	for _, name := range []string{model, mu.CanonicalModel} {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		if price, ok := pricing[key]; ok {
			return price, true
		}
	}
	return ModelPricing{}, false
}

// costFromModelUsage prices cumulative modelUsage counters: configured models
// use the configured rates, other models keep Claude Code's per-model costUSD.
// When no model matched a configured price, or modelUsage carries no token
// counters (some older builds and test fixtures only report contextWindow and
// costUSD), it returns the kernel total unchanged.
func costFromModelUsage(models map[string]modelUsage, kernelTotal float64, pricing map[string]ModelPricing) float64 {
	if len(models) == 0 || len(pricing) == 0 {
		return kernelTotal
	}
	total := 0.0
	sawTokens := false
	pricedAny := false
	for model, mu := range models {
		count := mu.InputTokens + mu.OutputTokens + mu.CacheReadInputTokens + mu.CacheCreationInputTokens
		if count == 0 {
			continue
		}
		sawTokens = true
		if price, ok := lookupPricing(pricing, model, mu); ok {
			pricedAny = true
			total += price.cost(mu)
		} else {
			total += mu.CostUSD
		}
	}
	if !sawTokens || !pricedAny {
		return kernelTotal
	}
	return total
}
