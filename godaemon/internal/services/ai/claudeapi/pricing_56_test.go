package claudeapi

import "testing"

func TestOpus56AndSonnet56ArePricedWithCacheReadAndWrite(t *testing.T) {
	n := int64(1_000_000)
	u := Usage{InputTokens: &n, OutputTokens: &n, CacheCreationInputTokens: &n, CacheReadInputTokens: &n}
	for model, want := range map[string]int64{"claude-opus-5-6": 29_200_000, "claude-opus-5-5": 29_200_000, "claude-sonnet-5-6": 14_600_000} {
		if got, ok := CostMicroUSD(model, u); !ok || got != want {
			t.Fatal(model, got, ok)
		}
		if ModelOutputTokens(model) != 128_000 {
			t.Fatal(model, ModelOutputTokens(model))
		}
	}
}
