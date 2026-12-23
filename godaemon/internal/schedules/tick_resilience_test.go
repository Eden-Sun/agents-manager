package schedules

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const twoBotSeed = baseSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','claude','tok2','2026-01-01T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','b2','2026-01-01T00:00:00.000Z');`

func tickWithin(t *testing.T, release func(), fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		release()
		<-done
		t.Fatal("the schedule tick waited for a bot lock another flow was holding")
		return nil
	}
}

func TestTickAnnouncesSettledSchedulesEvenWhenAnotherOneFailsToSettle(t *testing.T) {
	for _, tc := range []struct{ name, bad, good string }{
		{"failing row is visited last", "o2", "o1"},
		{"failing row is visited first", "o1", "o2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store, h := newRunner(t, baseSeed)
			insertRun(t, store, "r1", "running")
			for _, id := range []string{"1", "2"} {
				s := seedSchedule(t, store, "s"+id)
				seedOccurrence(t, store, s, "o"+id)
				insertTurn(t, store, "t"+id, "completed", "ok", nil)
				insertReply(t, store, "m"+id, "t"+id, "已完成")
				queue(t, store, "o"+id, "t"+id)
			}
			exec(t, store, "UPDATE schedules SET notify='all', next_due=NULL")
			exec(t, store, "INSERT INTO schedule_attempts (occurrence_id, attempt_no, outcome, outcome_summary, finished_at) VALUES (?,1,'success','','2026-12-02T09:00:30.000Z')", tc.bad)

			err := r.Tick(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.bad) {
				t.Fatalf("the tick must still report the occurrence it could not settle, got %v", err)
			}
			if o := getOcc(t, store, tc.good); o.Status != "done" {
				t.Fatalf("the healthy occurrence must settle in the same tick, status=%s", o.Status)
			}
			if o := getOcc(t, store, tc.bad); o.Status != "queued" {
				t.Fatalf("the failing occurrence must stay queued for the next tick, status=%s", o.Status)
			}
			if len(h.notices) != 1 || h.notices[0].OccurrenceID != tc.good || h.notices[0].Outcome != "success" {
				t.Fatalf("the committed result was never announced: notices=%+v", h.notices)
			}
			if !strings.Contains(strings.Join(h.events, ","), "schedules_changed") {
				t.Fatalf("events = %v", h.events)
			}
		})
	}
}

func TestSettleReturnsCommittedTransitionsTogetherWithTheError(t *testing.T) {
	_, store, _ := newRunner(t, baseSeed)
	for _, id := range []string{"1", "2"} {
		s := seedSchedule(t, store, "s"+id)
		seedOccurrence(t, store, s, "o"+id)
		insertTurn(t, store, "t"+id, "completed", "ok", nil)
		insertReply(t, store, "m"+id, "t"+id, "已完成")
		queue(t, store, "o"+id, "t"+id)
	}
	exec(t, store, "INSERT INTO schedule_attempts (occurrence_id, attempt_no, outcome, outcome_summary, finished_at) VALUES ('o2',1,'success','','2026-12-02T09:00:30.000Z')")
	ts, err := Settle(context.Background(), store, "2026-12-02T09:01:00.000Z", nil)
	if err == nil {
		t.Fatal("the failed occurrence must surface as an error")
	}
	if len(ts) != 1 || ts[0].OccurrenceID != "o1" {
		t.Fatalf("transitions = %+v", ts)
	}
}

func TestTickSkipsABotWhoseLockIsHeldAndStillServesTheOthers(t *testing.T) {
	r, store, h := newRunner(t, twoBotSeed)
	s1 := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s1, "o1")
	s2 := seedSchedule(t, store, "s2")
	exec(t, store, "UPDATE schedules SET bot_id='b2' WHERE id='s2'")
	s2.BotID = "b2"
	seedOccurrence(t, store, s2, "o2")
	exec(t, store, "UPDATE schedules SET next_due=NULL")

	held, err := h.lock.LockBot(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	if err := tickWithin(t, held.Unlock, func() error { return r.Tick(context.Background()) }); err != nil {
		t.Fatal(err)
	}
	if o := getOcc(t, store, "o2"); o.Status != "queued" {
		t.Fatalf("the other bot's schedule must not wait for b1's lock, status=%s", o.Status)
	}
	o1 := getOcc(t, store, "o1")
	if o1.Status != "pending" || o1.WaitingReason == nil || *o1.WaitingReason != "bot_busy" || o1.TurnID != nil {
		t.Fatalf("the locked bot's occurrence must stay pending as bot_busy: %+v", o1)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM turns WHERE conversation_id = 'c1'"); n != 0 {
		t.Fatalf("no turn may be written for a bot whose lock is not held, turns=%d", n)
	}

	held.Unlock()
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if o := getOcc(t, store, "o1"); o.Status != "queued" || o.WaitingReason != nil {
		t.Fatalf("the next tick must pick it up once the lock is free: %+v", o)
	}
}

func TestExpiringARetrySkipsABotWhoseLockIsHeld(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=1 WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "queued", "pending", nil)
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', attempt_no=2, turn_id='t1', scheduled_for='2020-01-01T00:00:00.000Z' WHERE id='o1'")
	const now = "2026-12-02T09:00:00.000Z"

	held, err := h.lock.LockBot(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	if err := tickWithin(t, held.Unlock, func() error { return r.expireQueuedRetries(context.Background(), now) }); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='t1'"); got != "queued" {
		t.Fatalf("nothing may change while another flow holds the bot lock, turn=%s", got)
	}
	if len(h.revoked) != 0 {
		t.Fatalf("revoked = %v", h.revoked)
	}

	held.Unlock()
	if err := r.expireQueuedRetries(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='t1'"); got != "failed" {
		t.Fatalf("the next round must revoke the expired retry, turn=%s", got)
	}
}

func TestRunNowStillWaitsForTheBotLock(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	held, err := h.lock.LockBot(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		ok, _ := r.Enqueue(context.Background(), "o1")
		done <- ok
	}()
	select {
	case <-done:
		t.Fatal("a user-triggered enqueue must wait for the bot lock, not skip the run")
	case <-time.After(200 * time.Millisecond):
	}
	held.Unlock()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("the enqueue must bind once the lock is released")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the enqueue never finished after the lock was released")
	}
	var o *Occurrence
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		o, err = GetOccurrence(context.Background(), q, "o1")
		return err
	}); err != nil || o == nil || o.Status != "queued" {
		t.Fatalf("occurrence = %+v err=%v", o, err)
	}
}
