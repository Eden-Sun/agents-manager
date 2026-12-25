package reconcile

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestARestartFinishesWhatTheFirstSendOfARunLeftHalfDone(t *testing.T) {
	longAgo := ago(30 * time.Minute)
	for _, tc := range []struct {
		name, status, delivery string
		awaitsStart            int64
	}{
		{"caught while sending", "in_flight", "pending", 0},
		{"already finished", "completed", "ok", 0},
		{"never reached the terminal", "failed", "failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			re := newRecEnv(t)
			bot := re.bot("waiters", "claude", "p-local")
			run := re.aRun(bot, "running", longAgo)
			first := re.aTurn(bot, &run, tc.status, tc.delivery, longAgo, nil)
			waiter := re.aTurn(bot, nil, "queued", "pending", longAgo, nil)
			if err := re.store.Write(context.Background(), func(q db.CoreConn) error {
				_, err := q.ExecContext(context.Background(), "UPDATE turns SET awaits_start=1 WHERE id IN (?,?)", first, waiter)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !re.rec.Pass(context.Background()) {
				t.Fatal("not done")
			}
			var got *db.Turn
			if err := re.store.Read(func(q db.CoreConn) (err error) {
				got, err = db.Fetch[db.Turn](context.Background(), q, waiter)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got.AwaitsStart != tc.awaitsStart || got.AwaitsIdle != 1-tc.awaitsStart || slices.Contains(re.turns.emitted, waiter) != (tc.awaitsStart == 0) {
				t.Fatal(got.AwaitsStart, got.AwaitsIdle, re.turns.emitted)
			}
		})
	}
}
