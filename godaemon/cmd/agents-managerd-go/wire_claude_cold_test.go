package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestAClaudeRunLearnsWhatAColdStartCosts(t *testing.T) {
	c, run, e := cacheLiveCore(t)
	close(e.release)
	wireExec(t, c, `UPDATE bots SET kind='claude' WHERE id=?`, run.BotID)
	reset := time.Now().Add(4 * time.Hour).Unix()
	c.run.quotaStore.Set("test-host", "claude", qm.Quota{FiveHour: &qm.Window{UsedPct: 10}, UpdatedAt: db.Now()})
	at := time.Now().UTC().Add(-time.Hour)
	var line string
	for i := range 4 {
		line = fmt.Sprintf(`{"model":{"id":"claude-fable-5-2"},"prompt_cache":{"requests":%d,"recache_tokens_if_cold":150000},"context_window":{"current_usage":{"input_tokens":0,"cache_creation_input_tokens":150000,"cache_read_input_tokens":0}},"rate_limits":{"five_hour":{"used_percentage":%d,"resets_at":%d}}}`, i+1, 10+7*i, reset)
		c.lcTurn.ledger.PromptCache().FeedStatusline(run.ID, line, at.Add(time.Duration(i)*time.Minute))
	}
	run.StatusJSON = &line
	c.refreshClaudeColdCost(t.Context(), run)
	if pct, window, ok := c.lcTurn.ledger.ColdCost(run.ID); !ok || pct != 7 || window != "" {
		t.Fatal(pct, window, ok)
	}
}
