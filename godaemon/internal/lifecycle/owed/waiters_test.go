package owed

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func waiters(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.exec(t, "UPDATE turns SET awaits_start=1 WHERE id='t'")
	e.exec(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, awaits_start, start_error) VALUES ('w1','c','web','queued','pending','2026-01-01T00:00:02.000Z',1,'old'),('w2','c','web','queued','pending','2026-01-01T00:00:03.000Z',1,NULL)")
	return e
}

func (e *env) waiting(t *testing.T, want int64) {
	t.Helper()
	for _, id := range []string{"w1", "w2"} {
		w := e.turn(t, id)
		eq(t, w.AwaitsStart, want, id)
		eq(t, w.AwaitsIdle, 1-want, id)
		if want == 0 {
			eq(t, w.StartError == nil, true, id)
		}
	}
}

func TestTheRestWaitForIdleInTheSameWriteThatRecordsTheFirstDelivery(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{"ok", "unknown"} {
		e := waiters(t)
		rec := stop.DeliveryRecord{Stored: stored}
		e.lose(t)
		eq(t, e.s.Delivered(testCtx, "b", "t", rec) != nil, true)
		e.waiting(t, 1)
		eq(t, e.turn(t, "t").Delivery, "pending", "兩件事一起沒寫成")
		e.heal(t)
		eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
		eq(t, e.turn(t, "t").Delivery, stored)
		e.waiting(t, 0)
	}
}

func TestARecordThatFailsAfterItsOwnRowRollsBackTogetherWithTheRest(t *testing.T) {
	t.Parallel()
	e := waiters(t)
	e.exec(t, "INSERT INTO refuse_waiters VALUES (1)")
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()) != nil, true)
	eq(t, e.turn(t, "t").Delivery, "pending")
	e.waiting(t, 1)
	e.exec(t, "DELETE FROM refuse_waiters")
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
	e.waiting(t, 0)
}

func TestClosingAsUnknownCountsAsSentAndAsFailedDoesNot(t *testing.T) {
	t.Parallel()
	for delivery, want := range map[string]int64{"unknown": 0, "failed": 1} {
		e := waiters(t)
		if _, err := e.s.Closed(testCtx, "b", "t", delivery, "note"); err != nil {
			t.Fatal(err)
		}
		e.waiting(t, want)
		eq(t, slices.Contains(e.f.turns, "w1"), want == 0, "改了才推")
	}
}

func TestALateRecordOfAnEndedRunOnlyTakesThoseWhoWaitedDuringIt(t *testing.T) {
	t.Parallel()
	for ended, want := range map[string]int64{"2026-01-01T00:00:01.500Z": 1, "2026-01-01T00:00:04.000Z": 0} {
		e := waiters(t)
		e.exec(t, "UPDATE runs SET state='exited', ended_at='"+ended+"' WHERE id='r'")
		eq(t, e.s.Delivered(testCtx, "b", "t", submitted()), error(nil))
		e.waiting(t, want)
	}
}
