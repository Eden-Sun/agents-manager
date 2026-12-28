package promptcache_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

func TestColdUSDPerModelAndTTL(t *testing.T) {
	store := promptcache.New(portstest.NewFakeClock(0))
	store.SetPricer(func(model string) (float64, float64, bool) {
		input, _, ok := claudeapi.PricePerMTok(model)
		return input, claudeapi.CacheReadMultiplier(model), ok
	})
	for _, c := range []struct {
		model, ttl string
		cold, warm any
	}{
		{"claude-fable-5-2", "1h", 4.8, 0.06},
		{"claude-fable-5-2[1m]", "5m", 3.0, 0.06},
		{"claude-opus-5-6", "1h", 2.4, 0.06},
		{"claude-sonnet-5-6", "1h", 1.2, 0.03},
		{"claude-haiku-5-5", "5m", 0.0375, 0.003},
		{"claude-unknown-9", "1h", nil, nil},
		{"claude-fable-5-2", "", nil, nil},
	} {
		run := map[string]any{"id": "r", "status_json": fmt.Sprintf(`{"model":{"id":%q},"prompt_cache":{"ttl":%q,"recache_tokens_if_cold":300000}}`, c.model, c.ttl)}
		store.Annotate(run, "claude", time.Now(), nil)
		pc := run["prompt_cache"].(map[string]any)
		if pc["cold_usd"] != c.cold || pc["warm_usd"] != c.warm {
			t.Fatal(c, pc["cold_usd"], pc["warm_usd"])
		}
	}
}
