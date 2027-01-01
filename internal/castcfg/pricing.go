package castcfg

import (
	"strings"
)

// ModelRate holds estimated USD pricing in microdollars ($1 = 1,000,000)
// per 1,000,000 tokens. Zero CacheReadPer1M or CacheWritePer1M falls back
// to InputPer1M when estimating cost.
type ModelRate struct {
	InputPer1M      int64
	CacheReadPer1M  int64
	CacheWritePer1M int64
	OutputPer1M     int64
}

// TokenUsage holds non-overlapping token buckets for one model call.
// InputTokens is non-cached input tokens only, so total input tokens is
// InputTokens + CacheReadTokens + CacheWriteTokens.
type TokenUsage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Total returns the sum of all non-overlapping token buckets.
func (u TokenUsage) Total() int64 {
	return nonNeg(u.InputTokens) + nonNeg(u.OutputTokens) + nonNeg(u.CacheReadTokens) + nonNeg(u.CacheWriteTokens)
}

// HasAny reports whether any token count is positive.
func (u TokenUsage) HasAny() bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheReadTokens > 0 || u.CacheWriteTokens > 0
}

type rateEntry struct {
	prefix string
	rate   ModelRate
}

// modelRates lists estimated microdollars per 1,000,000 tokens for known
// models. Lookup normalizes provider/vendor prefixes and matches exact IDs
// first, then the longest matching model prefix (so dated snapshots match
// their base model, and "-mini" wins over the base model).
// Models not in this table return ok=false and estimate at $0.
var modelRates = []rateEntry{
	// OpenAI
	{prefix: "gpt-4o-mini", rate: ModelRate{InputPer1M: 150_000, CacheReadPer1M: 75_000, OutputPer1M: 600_000}},
	{prefix: "gpt-4o", rate: ModelRate{InputPer1M: 2_500_000, CacheReadPer1M: 1_250_000, OutputPer1M: 10_000_000}},
	{prefix: "gpt-4-turbo", rate: ModelRate{InputPer1M: 10_000_000, OutputPer1M: 30_000_000}},
	{prefix: "gpt-4", rate: ModelRate{InputPer1M: 30_000_000, OutputPer1M: 60_000_000}},
	{prefix: "gpt-5-mini", rate: ModelRate{InputPer1M: 250_000, CacheReadPer1M: 25_000, OutputPer1M: 2_000_000}},
	{prefix: "gpt-5", rate: ModelRate{InputPer1M: 1_250_000, CacheReadPer1M: 125_000, OutputPer1M: 10_000_000}},
	{prefix: "o4-mini", rate: ModelRate{InputPer1M: 1_100_000, CacheReadPer1M: 275_000, OutputPer1M: 4_400_000}},
	{prefix: "o3-mini", rate: ModelRate{InputPer1M: 1_100_000, CacheReadPer1M: 550_000, OutputPer1M: 4_400_000}},
	{prefix: "o3", rate: ModelRate{InputPer1M: 2_000_000, CacheReadPer1M: 500_000, OutputPer1M: 8_000_000}},
	{prefix: "o1", rate: ModelRate{InputPer1M: 15_000_000, CacheReadPer1M: 7_500_000, OutputPer1M: 60_000_000}},

	// Anthropic
	{prefix: "claude-opus-5.5", rate: ModelRate{InputPer1M: 15_000_000, CacheReadPer1M: 1_500_000, CacheWritePer1M: 18_750_000, OutputPer1M: 75_000_000}},
	{prefix: "claude-opus-5-5", rate: ModelRate{InputPer1M: 15_000_000, CacheReadPer1M: 1_500_000, CacheWritePer1M: 18_750_000, OutputPer1M: 75_000_000}},
	{prefix: "claude-sonnet-5.5", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-sonnet-5-5", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-haiku-5.5", rate: ModelRate{InputPer1M: 1_000_000, CacheReadPer1M: 100_000, CacheWritePer1M: 1_250_000, OutputPer1M: 5_000_000}},
	{prefix: "claude-haiku-5-5", rate: ModelRate{InputPer1M: 1_000_000, CacheReadPer1M: 100_000, CacheWritePer1M: 1_250_000, OutputPer1M: 5_000_000}},
	{prefix: "claude-opus-4.5", rate: ModelRate{InputPer1M: 5_000_000, CacheReadPer1M: 500_000, CacheWritePer1M: 6_250_000, OutputPer1M: 25_000_000}},
	{prefix: "claude-opus-4-5", rate: ModelRate{InputPer1M: 5_000_000, CacheReadPer1M: 500_000, CacheWritePer1M: 6_250_000, OutputPer1M: 25_000_000}},
	{prefix: "claude-sonnet-4.6", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-sonnet-4-6", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-3.7-sonnet", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-3-7-sonnet", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-3.5-sonnet", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-3-5-sonnet", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 300_000, CacheWritePer1M: 3_750_000, OutputPer1M: 15_000_000}},
	{prefix: "claude-3.5-haiku", rate: ModelRate{InputPer1M: 800_000, CacheReadPer1M: 80_000, CacheWritePer1M: 1_000_000, OutputPer1M: 4_000_000}},
	{prefix: "claude-3-5-haiku", rate: ModelRate{InputPer1M: 800_000, CacheReadPer1M: 80_000, CacheWritePer1M: 1_000_000, OutputPer1M: 4_000_000}},

	// Google Gemini
	{prefix: "gemini-2.5-pro", rate: ModelRate{InputPer1M: 1_250_000, CacheReadPer1M: 312_500, OutputPer1M: 10_000_000}},
	{prefix: "gemini-2.5-flash", rate: ModelRate{InputPer1M: 300_000, CacheReadPer1M: 75_000, OutputPer1M: 2_500_000}},
	{prefix: "gemini-3.8-flash", rate: ModelRate{InputPer1M: 300_000, CacheReadPer1M: 75_000, OutputPer1M: 2_500_000}},
	{prefix: "gemini-3.1-pro", rate: ModelRate{InputPer1M: 1_250_000, CacheReadPer1M: 312_500, OutputPer1M: 10_000_000}},

	// DeepSeek
	{prefix: "deepseek-chat-v3-0324", rate: ModelRate{InputPer1M: 270_000, CacheReadPer1M: 70_000, OutputPer1M: 1_100_000}},
	{prefix: "deepseek-chat", rate: ModelRate{InputPer1M: 270_000, CacheReadPer1M: 70_000, OutputPer1M: 1_100_000}},
	{prefix: "deepseek-3.2", rate: ModelRate{InputPer1M: 270_000, CacheReadPer1M: 70_000, OutputPer1M: 1_100_000}},
	{prefix: "deepseek-v4.1-flash", rate: ModelRate{InputPer1M: 200_000, CacheReadPer1M: 50_000, OutputPer1M: 800_000}},

	// MiniMax
	{prefix: "minimax-m3.1-flash", rate: ModelRate{InputPer1M: 150_000, CacheReadPer1M: 15_000, OutputPer1M: 600_000}},
	{prefix: "minimax-m2.5", rate: ModelRate{InputPer1M: 300_000, CacheReadPer1M: 30_000, OutputPer1M: 1_200_000}},
	{prefix: "minimax-m2", rate: ModelRate{InputPer1M: 300_000, CacheReadPer1M: 30_000, OutputPer1M: 1_200_000}},

	// Meta Llama
	{prefix: "llama-4-maverick", rate: ModelRate{InputPer1M: 200_000, OutputPer1M: 600_000}},
	{prefix: "llama-4-scout", rate: ModelRate{InputPer1M: 100_000, OutputPer1M: 300_000}},
	{prefix: "llama-3.3-70b-instruct", rate: ModelRate{InputPer1M: 400_000, OutputPer1M: 400_000}},
	{prefix: "llama-3.1-70b-instruct", rate: ModelRate{InputPer1M: 400_000, OutputPer1M: 400_000}},
	{prefix: "llama-3.1-8b-instruct", rate: ModelRate{InputPer1M: 50_000, OutputPer1M: 50_000}},

	// Mistral
	{prefix: "mistral-large", rate: ModelRate{InputPer1M: 2_000_000, OutputPer1M: 6_000_000}},
	{prefix: "mistral-nemo", rate: ModelRate{InputPer1M: 150_000, OutputPer1M: 150_000}},

	// Cohere
	{prefix: "command-r-plus-08-2024", rate: ModelRate{InputPer1M: 2_500_000, OutputPer1M: 10_000_000}},
	{prefix: "command-r7b-12-2024", rate: ModelRate{InputPer1M: 37_500, OutputPer1M: 150_000}},

	// xAI
	{prefix: "grok-4.7", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 750_000, OutputPer1M: 15_000_000}},
	{prefix: "grok-4.20", rate: ModelRate{InputPer1M: 3_000_000, CacheReadPer1M: 750_000, OutputPer1M: 15_000_000}},

	// OpenCode Go
	{prefix: "kimi-k3", rate: ModelRate{InputPer1M: 600_000, CacheReadPer1M: 150_000, OutputPer1M: 2_500_000}},
	{prefix: "glm-5.3-flash", rate: ModelRate{InputPer1M: 150_000, CacheReadPer1M: 37_500, OutputPer1M: 600_000}},
}

// ModelRateFor returns the estimated token rate for model.
// Local keyless models (such as ollama/*) and unknown models return ok=false.
func ModelRateFor(model string) (ModelRate, bool) {
	raw := strings.ToLower(strings.TrimSpace(model))
	if raw == "" {
		return ModelRate{}, false
	}
	if inf, ok := InferenceFor(model); ok && inf.Keyless {
		return ModelRate{}, false
	}
	if strings.HasPrefix(raw, "ollama/") || strings.HasSuffix(raw, ":free") {
		return ModelRate{}, false
	}
	canon := canonicalModelName(raw)
	if canon == "" {
		return ModelRate{}, false
	}
	var best rateEntry
	found := false
	for _, entry := range modelRates {
		if canon == entry.prefix {
			return entry.rate, true
		}
		if matchesModelPrefix(canon, entry.prefix) {
			if !found || len(entry.prefix) > len(best.prefix) {
				best = entry
				found = true
			}
		}
	}
	if !found {
		return ModelRate{}, false
	}
	return best.rate, true
}

// EstimateModelCostMicro returns the estimated USD cost in microdollars
// ($1 = 1,000,000) for one model call. Unpriced or keyless models return 0.
func EstimateModelCostMicro(model string, usage TokenUsage) int64 {
	rate, ok := ModelRateFor(model)
	if !ok {
		return 0
	}
	return EstimateRateCostMicro(rate, usage)
}

// EstimateRateCostMicro computes microdollars from an explicit ModelRate.
func EstimateRateCostMicro(rate ModelRate, usage TokenUsage) int64 {
	cacheReadRate := rate.CacheReadPer1M
	if cacheReadRate <= 0 {
		cacheReadRate = rate.InputPer1M
	}
	cacheWriteRate := rate.CacheWritePer1M
	if cacheWriteRate <= 0 {
		cacheWriteRate = rate.InputPer1M
	}
	return scalePer1M(usage.InputTokens, rate.InputPer1M) +
		scalePer1M(usage.CacheReadTokens, cacheReadRate) +
		scalePer1M(usage.CacheWriteTokens, cacheWriteRate) +
		scalePer1M(usage.OutputTokens, rate.OutputPer1M)
}

func canonicalModelName(raw string) string {
	// Drop any provider/vendor path prefixes (e.g. openrouter/anthropic/claude-sonnet-4.6).
	if idx := strings.LastIndex(raw, "/"); idx >= 0 {
		raw = raw[idx+1:]
	}
	// Strip OpenRouter routing suffixes such as ":free" or ":nitro".
	if idx := strings.Index(raw, ":"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

func matchesModelPrefix(canon, prefix string) bool {
	if !strings.HasPrefix(canon, prefix) {
		return false
	}
	if len(canon) == len(prefix) {
		return true
	}
	next := canon[len(prefix)]
	return next == '-' || next == '_' || next == '.'
}

func scalePer1M(tokens, ratePer1M int64) int64 {
	if tokens <= 0 || ratePer1M <= 0 {
		return 0
	}
	const million = 1_000_000
	q := tokens / million
	r := tokens % million
	return q*ratePer1M + (r*ratePer1M+million/2)/million
}

func nonNeg(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
