package apicap

import (
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestAnUnreadableLedgerDoesNotStopAPromptBeforeItIsSent(t *testing.T) {
	st, path := testdb.ShadowStore(t, seed)
	c := Checker{Store: st, Limits: limits{l: Limits{
		ClaudeUSD: f(1), ClaudeSince: s("2026-11-01T00:00:00Z"), OpenAIUSD: f(2), OpenAISince: s("2026-11-01T00:00:00Z"),
	}}}
	attempt(t, st, "a", "anthropic", "recorded", 1_500_000, 0, "2026-11-02T00:00:00Z")
	attempt(t, st, "o", "openai", "recorded", 2_500_000, 0, "2026-11-02T00:00:00Z")
	for _, kind := range []string{"claude-api", "openai-api"} {
		if reached, _, _, err := c.TotalCapReached(t.Context(), kind); err != nil || !reached {
			t.Fatalf("%s: reached %v (%v), want the cap to hold while the ledger is readable", kind, reached, err)
		}
	}
	outside, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer outside.Close()
	if _, err := outside.ExecContext(t.Context(), "ALTER TABLE api_bot_attempts RENAME TO elsewhere"); err != nil {
		t.Fatal(err)
	}
	for kind, capMicro := range map[string]int64{"claude-api": 1_000_000, "openai-api": 2_000_000} {
		if reached, _, _, err := c.TotalCapReached(t.Context(), kind); err != nil || reached {
			t.Errorf("%s: reached %v (%v), want the prompt let through to the reservation", kind, reached, err)
		}
		if ok, _, spent, err := c.AllowedForKind(t.Context(), kind, capMicro+1); err != nil || ok || spent != 0 {
			t.Errorf("%s: a reservation above the whole cap: ok %v, spent %v (%v)", kind, ok, spent, err)
		}
	}
}
