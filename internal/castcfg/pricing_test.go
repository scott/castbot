package castcfg

import "testing"

func TestModelRateForManifestModels(t *testing.T) {
	models, err := Models()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		inf, ok := InferenceFor(m.ID)
		if !ok {
			continue
		}
		rate, priced := ModelRateFor(m.ID)
		if inf.Keyless {
			if priced {
				t.Fatalf("keyless model %q should not be priced, got %+v", m.ID, rate)
			}
			continue
		}
		if !priced || rate.InputPer1M <= 0 || rate.OutputPer1M <= 0 {
			t.Fatalf("manifest keyed model %q missing positive pricing: priced=%v rate=%+v", m.ID, priced, rate)
		}
	}
}

func TestModelRateForMatchingAndUnpriced(t *testing.T) {
	// Mini must win over base gpt-4o.
	mini, ok := ModelRateFor("openai-api/gpt-4o-mini-2024-07-18")
	if !ok || mini.InputPer1M != 150_000 {
		t.Fatalf("gpt-4o-mini snapshot got ok=%v rate=%+v", ok, mini)
	}
	base, ok := ModelRateFor("openrouter/openai/gpt-4o:nitro")
	if !ok || base.InputPer1M != 2_500_000 {
		t.Fatalf("openrouter gpt-4o got ok=%v rate=%+v", ok, base)
	}
	// Unknown model returns ok=false and $0 cost.
	if _, ok := ModelRateFor("openai-api/custom-unpriced-model"); ok {
		t.Fatal("expected unpriced model to return ok=false")
	}
	if cost := EstimateModelCostMicro("openai-api/custom-unpriced-model", TokenUsage{InputTokens: 100_000, OutputTokens: 50_000}); cost != 0 {
		t.Fatalf("unpriced model cost = %d, want 0", cost)
	}
	// Ollama stays $0.
	if cost := EstimateModelCostMicro("ollama/qwen3", TokenUsage{InputTokens: 500_000, OutputTokens: 200_000}); cost != 0 {
		t.Fatalf("ollama cost = %d, want 0", cost)
	}
}

func TestEstimateModelCostMicroMath(t *testing.T) {
	// gpt-4o: $2.50/1M input, $1.25/1M cached read, $10.00/1M output.
	// 100k uncached input = $0.25 (250,000 micro)
	// 200k cached read    = $0.25 (250,000 micro)
	// 50k output          = $0.50 (500,000 micro)
	// Total = $1.00 = 1,000,000 micro.
	got := EstimateModelCostMicro("openai-api/gpt-4o", TokenUsage{
		InputTokens:     100_000,
		CacheReadTokens: 200_000,
		OutputTokens:    50_000,
	})
	if got != 1_000_000 {
		t.Fatalf("gpt-4o cost = %d, want 1000000", got)
	}

	// Anthropic cache read + cache write rates.
	// claude-sonnet-5-5: $3/1M input, $0.30/1M cache read, $3.75/1M cache write, $15/1M output.
	// 1M input + 1M cache read + 1M cache write + 1M output = $22.05 = 22,050,000 micro.
	got = EstimateModelCostMicro("anthropic-api/claude-sonnet-5-5", TokenUsage{
		InputTokens:      1_000_000,
		CacheReadTokens:  1_000_000,
		CacheWriteTokens: 1_000_000,
		OutputTokens:     1_000_000,
	})
	if got != 22_050_000 {
		t.Fatalf("anthropic cost = %d, want 22050000", got)
	}

	// MiniMax M3.1-Flash: $0.15/1M input, $0.015/1M cache read, $0.60/1M output.
	// 1M input + 10M cache read + 500k output = $0.15 + $0.15 + $0.30 = $0.60 = 600,000 micro.
	if rate, ok := ModelRateFor("digitalocean/minimax-m3.1-flash"); !ok || rate.InputPer1M != 150_000 || rate.CacheReadPer1M != 15_000 || rate.OutputPer1M != 600_000 {
		t.Fatalf("minimax-m3.1-flash rate ok=%v rate=%+v", ok, rate)
	}
	got = EstimateModelCostMicro("digitalocean/minimax-m3.1-flash", TokenUsage{
		InputTokens:     1_000_000,
		CacheReadTokens: 10_000_000,
		OutputTokens:    500_000,
	})
	if got != 600_000 {
		t.Fatalf("minimax-m3.1-flash cost = %d, want 600000", got)
	}

	// Negative token counts clamp to 0.
	got = EstimateModelCostMicro("openai-api/gpt-4o", TokenUsage{InputTokens: -10, OutputTokens: -5})
	if got != 0 {
		t.Fatalf("negative tokens cost = %d, want 0", got)
	}
}
