package main

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestAClaudeStopOnlyClearsALimitOlderThanTheAnsweredRunsDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, host, run, reply string
		age                    time.Duration
		clear                  bool
	}{
		{"sent after hit", "local", "r", "done", 5 * time.Minute, true},
		{"sent before hit", "local", "r", "done", 15 * time.Minute, false},
		{"banner", "local", "r", "You've hit your Fable limit · resets 6am (UTC)", 5 * time.Minute, false},
		{"remote clock behind", "far", "r", "done", 5 * time.Minute, true},
		{"previous run", "local", "old", "done", 5 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := l12Core(t, l6Turn)
			defer l12Stop(t, w)
			now := w.clock.Now().UTC()
			at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339Nano) }
			l12Exec(t, w.core, "UPDATE projects SET host=? WHERE id='p'", tc.host)
			l12Exec(t, w.core, "UPDATE runs SET agent_status='working',started_at=?,native_session_id='sess' WHERE id='r'", at(time.Hour))
			l12Exec(t, w.core, "INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at,native_session_id) VALUES('old','b','exited','idle',?,?,'sess')", at(3*time.Hour), at(2*time.Hour))
			l12Exec(t, w.core, "UPDATE turns SET created_at=?,delivered_at=? WHERE id='t'", at(tc.age), at(tc.age))
			q := w.run.quotaStore
			until := at(-time.Hour)
			hit := quota.LimitHit{At: at(10 * time.Minute), Message: l14Banner, Until: &until}
			if !q.RestoreLimitHit(tc.host, "claude", hit) {
				t.Fatal("cannot seed the limit")
			}
			received := at(time.Second)
			if tc.host != "local" {
				received = at(30 * time.Minute)
			}
			b := hookrecv.HookBody{BotID: "b", Provider: "claude", RunID: &tc.run, ReceivedAt: &received, Payload: map[string]any{
				"hook_event_name": "Stop", "session_id": "sess", "prompt_id": "prompt", "last_assistant_message": tc.reply,
			}}
			l6Bounded(t, w, "Claude Stop", func(ctx context.Context) error { return w.lcObs.hooks.ProcessFor(ctx, b, nil) })
			if tc.run == "old" {
				l12Want(t, "current turn", l6Turns(t, w), "t in_flight ok run=r")
			} else {
				l12Want(t, "answered run", l6Turns(t, w), "t completed ok run=r")
				l12Want(t, "reply", l12Rows(t, w.core, "SELECT content FROM messages WHERE role='assistant' AND turn_id='t'"), tc.reply)
			}
			got, ok := q.Get(quota.QuotaKey(tc.host, "claude"))
			if !ok || (got.LimitHit == nil) != tc.clear || got.LimitHit != nil && got.LimitHit.At != hit.At {
				t.Fatalf("hit = %+v, want cleared=%v", got.LimitHit, tc.clear)
			}
		})
	}
}
