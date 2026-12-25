package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func newWaiters(t *testing.T) *env {
	t.Helper()
	e := newThree(t)
	e.f.autoFlush = false
	e.exec("UPDATE turns SET awaits_start=1, awaits_idle=0")
	return e
}

func (e *env) flags(id string) string {
	return e.scalar("SELECT status || '/' || awaits_start || '/' || awaits_idle FROM turns WHERE id=?", id)
}

func (e *env) wantFlags(why string, want ...string) {
	e.t.Helper()
	for i, id := range []string{"q", "q2", "q3"} {
		if got := e.flags(id); got != want[i] {
			e.t.Fatal(why, id, got, want[i])
		}
	}
}

func TestARunThatEndsBeforeTheFirstSendIsRecordedTakesTheRestWithIt(t *testing.T) {
	for name, deliver := range map[string]func(string, bool) (Delivered, error){
		"submitted": func(string, bool) (Delivered, error) { return Delivered{Kind: Submitted}, nil },
		"unknown":   func(string, bool) (Delivered, error) { return Delivered{}, errors.New("no answer") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newWaiters(t)
			e.f.deliver = deliver
			e.f.recordErr = errors.New("disk I/O error")
			_ = e.flushErr()
			e.wantFlags("the record was lost", "in_flight/1/0", "queued/1/0", "queued/1/0")
			e.restart("boot-2")
			if got, _ := exit(e); got != ExitRecorded {
				t.Fatal(got)
			}
			e.wantFlags("sent in the ended run", "failed/1/0", "failed/0/1", "failed/0/1")
			if e.notes("q2") != "1" || e.notes("q3") != "1" {
				t.Fatal(e.notes("q2"), e.notes("q3"))
			}
		})
	}
}

func TestARunThatDiesWhileTheFirstOneIsBeingTypedTakesTheRestWithIt(t *testing.T) {
	e := newWaiters(t)
	e.f.deliver = func(string, bool) (Delivered, error) {
		exit(e)
		return Delivered{Kind: Submitted}, nil
	}
	_ = e.flushErr()
	e.wantFlags("typing had begun", "failed/1/0", "failed/0/1", "failed/0/1")
}

func TestARunThatDiesBeforeAnythingIsTypedLeavesTheRestWaitingForAStart(t *testing.T) {
	e := newWaiters(t)
	e.f.window = nil
	e.f.notReady = errors.New("pane gone")
	calls := 0
	e.s.beforeClaim = func(string) { calls++ }
	e.f.deliver = func(string, bool) (Delivered, error) { t.Fatal("typed"); return Delivered{}, nil }
	e.f.recordErr = nil
	e.exec("CREATE TRIGGER no_put_back BEFORE UPDATE OF status ON turns WHEN OLD.status='in_flight' AND NEW.status='queued' BEGIN SELECT RAISE(ABORT,'injected'); END")
	if e.flushErr() == nil || calls != 1 {
		t.Fatal("the put back must fail", calls)
	}
	exit(e)
	e.wantFlags("nothing was typed", "failed/1/0", "queued/1/0", "queued/1/0")
}

func TestAConfirmedNoSendKeepsTheRestWaitingAndTheNextGoesOutInOrder(t *testing.T) {
	for name, first := range map[string]func() (Delivered, error){
		"not retryable": func() (Delivered, error) {
			return Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}, nil
		},
		"blocked": func() (Delivered, error) { return Delivered{}, &herdr.HerdrError{Code: "agent_blocked", Message: "no"} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newWaiters(t)
			calls := 0
			e.f.deliver = func(string, bool) (Delivered, error) {
				if calls++; calls == 1 {
					return first()
				}
				return Delivered{Kind: Submitted}, nil
			}
			e.flush()
			e.wantFlags("nothing reached the terminal", "failed/1/0", "queued/1/0", "queued/1/0")
			e.flush()
			e.wantFlags("the next one went out", "failed/1/0", "in_flight/1/0", "queued/0/1")
			if got := e.f.typed[len(e.f.typed)-1]; got != "B" {
				t.Fatal(got)
			}
		})
	}
}

func TestAConfirmedNoSendThatCouldNotBeRecordedStillKeepsTheRestWhenTheRunEnds(t *testing.T) {
	e := newWaiters(t)
	e.f.recordErr = errors.New("disk I/O error")
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}, nil
	}
	if e.flushErr() == nil {
		t.Fatal("the close must fail")
	}
	exit(e)
	e.wantFlags("nothing reached the terminal", "failed/1/0", "queued/1/0", "queued/1/0")
}

func TestARunEndedAfterAConfirmedNoSendLeavesTheRestForTheNextStart(t *testing.T) {
	e := newWaiters(t)
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}, nil
	}
	e.flush()
	exit(e)
	e.wantFlags("they may start the bot", "failed/1/0", "queued/1/0", "queued/1/0")
}

func TestAMessageSentInAnEarlierRunDoesNotTouchTheNextRunsWaiters(t *testing.T) {
	e := newWaiters(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at) VALUES ('old','b','exited','idle','s','t')")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, awaits_start, created_at) VALUES ('was','c','old','web','completed','ok',1,'2025-01-01T00:00:00.000Z')")
	if err := e.f.DeliveredOwed(context.Background(), "b", "was", DeliveryRecord{Stored: "ok"}); err != nil {
		t.Fatal(err)
	}
	exit(e)
	e.wantFlags("still waiting for a start", "queued/1/0", "queued/1/0", "queued/1/0")
}

func TestARetryableNoSendKeepsEveryoneWaitingInOrder(t *testing.T) {
	e := newWaiters(t)
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: "busy", Retry: true}, nil
	}
	e.flush()
	e.wantFlags("put back", "queued/1/0", "queued/1/0", "queued/1/0")
	e.f.deliver = nil
	e.clock.Advance(16 * time.Second)
	e.flush()
	if e.typedTexts() != "A" {
		t.Fatal(e.typedTexts())
	}
}
