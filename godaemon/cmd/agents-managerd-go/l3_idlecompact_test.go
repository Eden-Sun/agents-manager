package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func l3IdleCodex(t *testing.T, composer string) (*core, *l3Pane) {
	t.Helper()
	c, pane := l3Core(t, "UPDATE bots SET kind='codex', is_primary=0;")
	at := l3At(55 * time.Minute)
	l3Exec(t, c, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at, completed_at) VALUES ('t-real','c','r','web','completed','ok','hi',?,?)`, at, at)
	id := l3Rows(t, c, "SELECT pane_id FROM runs WHERE id='r'")[0]
	pane.edit(func(p *l3Pane) { p.fixed = map[string]string{id: "• Done.\n\n" + composer + "\n"} })
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	line := fmt.Sprintf(`{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":300000,"cached_input_tokens":0,"output_tokens":1},"model_context_window":400000}}}`+"\n", at)
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	c.lcTurn.ledger.PromptCache().RefreshLocal(context.Background(), localfs.New(), "r", "s", func(context.Context) (string, bool) { return path, true })
	return c, pane
}

func TestAnIdleCodexExecutorIsCompactedOnceThroughTheRealPath(t *testing.T) {
	c, pane := l3IdleCodex(t, "› ")
	for range 3 {
		c.lcTurn.keepWarm.Sweep(context.Background())
	}
	pane.mu.Lock()
	typed := append([]string(nil), pane.typed...)
	pane.mu.Unlock()
	wantL3(t, "typed", typed, "/compact")
	wantL3(t, "turns", l3Rows(t, c, "SELECT origin||' '||prompt_text||' '||status FROM turns WHERE id<>'t-real'"), "external /compact in_flight")
	wantL3(t, "receipts", l3Rows(t, c, "SELECT status||'/'||note_written FROM primary_cache_actions"), "done/1")
}

func TestAnIdleCodexExecutorWithADraftIsLeftAloneAndTheClaimReleased(t *testing.T) {
	c, pane := l3IdleCodex(t, "› my draft")
	c.lcTurn.keepWarm.Sweep(context.Background())
	pane.mu.Lock()
	defer pane.mu.Unlock()
	if len(pane.typed) != 0 {
		t.Fatal(pane.typed)
	}
	wantL3(t, "receipts", l3Rows(t, c, "SELECT status FROM primary_cache_actions"))
}

func TestIdleCompactionStopsWhenTheAccountsQuotaIsUsedUp(t *testing.T) {
	c, pane := l3IdleCodex(t, "› ")
	reset := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	c.run.quotaStore.Set("local", "codex", quota.Quota{FiveHour: &quota.Window{UsedPct: 100, ResetsAt: &reset}, Source: "test", UpdatedAt: l3At(0)})
	c.lcTurn.keepWarm.Sweep(context.Background())
	pane.mu.Lock()
	defer pane.mu.Unlock()
	if len(pane.typed) != 0 {
		t.Fatal(pane.typed)
	}
}

func TestQuotaUsedUp(t *testing.T) {
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	later, earlier := "2026-12-27T09:00:00Z", "2026-12-27T07:00:00Z"
	win := func(used float64) *quota.Window { return &quota.Window{UsedPct: used, ResetsAt: &later} }
	hit := func(until string) *quota.LimitHit {
		bucket := "seven_day"
		return &quota.LimitHit{Message: "limit", Until: &until, At: earlier, Bucket: &bucket}
	}
	for name, c := range map[string]struct {
		q          quota.Quota
		noFiveHour bool
		want       bool
	}{
		"roomy":             {quota.Quota{FiveHour: win(50), SevenDay: win(50)}, false, false},
		"no reading":        {quota.Quota{}, false, false},
		"5h used up":        {quota.Quota{FiveHour: win(100), SevenDay: win(10)}, false, true},
		"5h does not count": {quota.Quota{FiveHour: win(100), SevenDay: win(10)}, true, false},
		"week used up":      {quota.Quota{FiveHour: win(1), SevenDay: win(100)}, false, true},
		"limit hit":         {quota.Quota{LimitHit: hit(later)}, false, true},
		"old limit hit":     {quota.Quota{LimitHit: hit(earlier)}, false, false},
	} {
		if got := quotaUsedUp(c.q, c.noFiveHour, nil, now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
