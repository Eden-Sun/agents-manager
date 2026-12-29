package promptcache_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

func TestCodexColdUSDHasNoWriteSurcharge(t *testing.T) {
	for _, c := range []struct {
		model      string
		cold, warm any
	}{
		{"gpt-6.3-astra", 2.4, 0.12},
		{"gpt-6.3-sol", 0.6, 0.03},
		{"gpt-6.3-unknown", nil, nil},
	} {
		clock := portstest.NewFakeClock(0)
		store := promptcache.New(clock)
		store.SetPricer(func(model string) (float64, float64, bool) {
			p, ok := openai.FindPriceTable(model)
			if !ok {
				return 0, 0, false
			}
			return float64(p.Input) / 1e6, float64(p.CacheRead) / float64(p.Input), true
		})
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		text := fmt.Sprintf(`{"type":"turn_context","payload":{"model":%q}}`+"\n"+
			`{"timestamp":"2026-12-29T00:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":300000,"cached_input_tokens":0},"model_context_window":1000000}}}`+"\n", c.model)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		store.RefreshLocal(t.Context(), localfs.New(), "r", "s", func(context.Context) (string, bool) { return path, true })
		run := map[string]any{"id": "r"}
		store.Annotate(run, "codex", clock.Now(), nil)
		pc := run["prompt_cache"].(map[string]any)
		if pc["cold_usd"] != c.cold || pc["warm_usd"] != c.warm {
			t.Fatal(c, pc["cold_usd"], pc["warm_usd"])
		}
	}
}
