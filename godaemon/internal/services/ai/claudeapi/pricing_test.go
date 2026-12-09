package claudeapi

import "testing"

func TestMicroUSDPricingPerModel(t *testing.T) {
	u := Usage{
		InputTokens:              ptr(int64(1_000_000)),
		OutputTokens:             ptr(int64(1_000_000)),
		CacheCreationInputTokens: ptr(int64(1_000_000)),
		CacheReadInputTokens:     ptr(int64(1_000_000)),
	}
	cases := map[string]int64{
		"claude-haiku-5-5": 735_000,
		"claude-opus-5-5":  29_200_000,
		"claude-fable-5-1": 72_750_000,
	}
	for model, want := range cases {
		got, ok := CostMicroUSD(model, u)
		if !ok || got != want {
			t.Errorf("CostMicroUSD(%s) = %d, %v; want %d", model, got, ok, want)
		}
	}
	if _, ok := CostMicroUSD("gpt-x", u); ok {
		t.Error("an unknown model must not guess a price")
	}
}

func TestFable52IsPricedEightFortyAndOlderFableStaysTenFifty(t *testing.T) {
	check := func(model string, in, out float64) {
		t.Helper()
		gi, go2, ok := PricePerMTok(model)
		if !ok || gi != in || go2 != out {
			t.Errorf("PricePerMTok(%s) = %v, %v, %v; want %v, %v", model, gi, go2, ok, in, out)
		}
	}
	check("claude-fable-5-2", 8, 40)
	check("claude-fable-5-2-20261101", 8, 40)
	check("claude-fable-5", 10, 50)
	check("claude-fable-5-1", 10, 50)
	check("claude-opus-5-5", 4, 20)
}

func TestCacheReadUsesEachModelsOfficialMultiplier(t *testing.T) {
	read := func(model string) int64 {
		t.Helper()
		got, ok := CostMicroUSD(model, Usage{CacheReadInputTokens: ptr(int64(1_000_000))})
		if !ok {
			t.Fatalf("no price for %s", model)
		}
		return got
	}
	if got := read("claude-fable-5-2"); got != 200_000 {
		t.Errorf("fable 5.2 cache read = %d; want 200000 ($0.20/M)", got)
	}
	if got := read("claude-fable-5-1"); got != 250_000 {
		t.Errorf("fable 5.1 cache read = %d; want 250000", got)
	}
	if got := read("claude-fable-5"); got != 1_000_000 {
		t.Errorf("fable 5 cache read = %d; want 1000000 (0.1x)", got)
	}
	if got := read("claude-opus-5-5"); got != 200_000 {
		t.Errorf("opus 5.5 cache read = %d; want 200000", got)
	}
	if got := read("claude-sonnet-5-5"); got != 100_000 {
		t.Errorf("sonnet 5.5 cache read = %d; want 100000", got)
	}
	if got := read("claude-sonnet-5"); got != 200_000 {
		t.Errorf("sonnet 5 cache read = %d; want 200000 (0.1x)", got)
	}
	if got := read("claude-haiku-5-5"); got != 10_000 {
		t.Errorf("haiku 5.5 cache read = %d; want 10000", got)
	}
}

func ptr[T any](v T) *T { return &v }
