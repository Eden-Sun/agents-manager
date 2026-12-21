package pricing

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestOpus56IsPricedAndOpus55KeepsItsSnapshot(t *testing.T) {
	want := Rates{Input: 40, Write5m: 50, Write1h: 80, Read: 2, Output: 200, Version: "claude-opus-5-6-global-2026-12-21"}
	if got := mustRates(t, "claude-opus-5-6"); got != want {
		t.Fatal(got)
	}
	if got := mustRates(t, "claude-opus-5-5"); got.Version != "claude-opus-5-5-global-2026-11-14" || got.Write1h != 80 || got.Read != 2 {
		t.Fatal(got)
	}
	cost, ok := RunningCostMicrousd("claude-opus-5-6", false, true, Progress{InputTokens: 1_000_000, CacheCreationTokens: 1_000_000, CacheReadTokens: 1_000_000, OutputTokens: 1_000_000})
	if !ok || cost != 32_200_000 {
		t.Fatal(cost, ok)
	}
}

func TestFastIsRefusedForOpus56BeforeAnythingIsPriced(t *testing.T) {
	opts := quoteOpts("claude-opus-5-6", true, 1024, false)
	if _, err := core.NewRequestEnvelope(opts, "system", []core.Message{{Role: "user", Content: "x"}}); err == nil {
		t.Fatal("fast on claude-opus-5-6 must not be encodable")
	}
	if config.APIBotFastSupported("claude-opus-5-6") || !config.APIBotFastSupported("claude-opus-5-5") || !config.APIBotFastSupported("claude-fable-5-2") {
		t.Fatal("fast availability")
	}
}
