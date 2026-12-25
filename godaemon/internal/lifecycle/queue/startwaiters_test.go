package queue

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const waits = "queued/1/0"

func newWaiters(t *testing.T) *env {
	t.Helper()
	e := newThree(t)
	e.f.autoFlush = false
	e.exec("UPDATE turns SET awaits_start=1, awaits_idle=0")
	return e
}

func (e *env) wantFlags(why string, want ...string) {
	e.t.Helper()
	for i, id := range []string{"q", "q2", "q3"} {
		if got := e.scalar("SELECT status || '/' || awaits_start || '/' || awaits_idle FROM turns WHERE id=?", id); got != want[i] {
			e.t.Fatal(why, id, got, want[i])
		}
	}
}

func (e *env) nextRunTakes(want ...string) {
	e.t.Helper()
	e.s.RevokeAllOrphanedQueuedTurns(context.Background())
	if e.notes("q2") != "0" || e.notes("q3") != "0" {
		e.t.Fatal("a waiting message was revoked")
	}
	e.f.mu.Lock()
	e.f.typed, e.f.deliver, e.f.recordErr, e.f.notReady = nil, nil, nil, nil
	e.f.mu.Unlock()
	e.exec("DROP TRIGGER IF EXISTS no_put_back")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','w1:p2','t2')")
	for _, id := range want {
		e.flush()
		if got := e.scalar("SELECT status || '/' || run_id FROM turns WHERE id=?", id); got != "in_flight/r2" {
			e.t.Fatal(id, got)
		}
		e.exec("UPDATE turns SET status='completed' WHERE id=?", id)
	}
	if e.scalar("SELECT COUNT(*) FROM turns WHERE status='queued'") != "0" {
		e.t.Fatal("something is still queued")
	}
}

func TestAnEndedRunLeavesTheWaitingOnesForTheNextWhateverHappenedToTheFirst(t *testing.T) {
	ended := func(e *env) { exit(e) }
	for name, c := range map[string]struct {
		during  func(*env)
		result  Delivered
		err     error
		storage error
	}{
		"sent, then ended":                    {result: Delivered{Kind: Submitted}},
		"ended before it was recorded":        {result: Delivered{Kind: Submitted}, storage: errors.New("disk I/O error")},
		"ended while typing":                  {during: ended, result: Delivered{Kind: Submitted}},
		"no answer":                           {err: errors.New("no answer")},
		"blocked":                             {err: &herdr.HerdrError{Code: "agent_blocked", Message: "no"}},
		"herdr unreachable before typing":     {err: &herdr.HerdrError{Code: "unavailable", Message: "dial"}},
		"refused for good":                    {result: Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}},
		"refused for good, ended in between":  {during: ended, result: Delivered{Kind: NotAttempted, Reason: "pane_reused"}},
		"refused for now, ended in between":   {during: ended, result: Delivered{Kind: NotAttempted, Reason: "composer_unreadable", Retry: true}},
		"refused for good, never recorded":    {result: Delivered{Kind: NotAttempted, Reason: "pane_reused"}, storage: errors.New("disk I/O error")},
		"text in the composer, not submitted": {result: Delivered{Kind: NotAttempted, Reason: "agent_blocked", InBox: true}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWaiters(t)
			e.f.recordErr = c.storage
			e.f.deliver = func(string, bool) (Delivered, error) {
				if c.during != nil {
					c.during(e)
				}
				return c.result, c.err
			}
			_ = e.flushErr()
			exit(e)
			e.wantFlags("the first one is over, the rest wait", "failed/1/0", waits, waits)
			e.f.recordErr = nil
			if err := e.f.DeliveredOwed(context.Background(), "b", "q", DeliveryRecord{Stored: "ok"}); err != nil {
				t.Fatal(err)
			}
			e.wantFlags("a late record changes nothing", "failed/1/0", waits, waits)
			e.nextRunTakes("q2", "q3")
			if e.typedTexts() != "B,C" {
				t.Fatal(e.typedTexts())
			}
		})
	}
}

func TestARestartOfTheDaemonBetweenTwoRunsKeepsTheWaitingOnes(t *testing.T) {
	e := newWaiters(t)
	e.flush()
	e.exec("UPDATE turns SET status='completed' WHERE id='q'")
	exit(e)
	e.restart("boot-2")
	if _, err := e.s.RearmRetries(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.tasks.Wait()
	e.wantFlags("still waiting", "completed/1/0", waits, waits)
	if !slices.Contains(e.f.gone, "b") {
		t.Fatal("start_error is told why", e.f.gone)
	}
	e.nextRunTakes("q2", "q3")
}

func TestAWaitingMessageBehindTheFirstTurnOfARunNeedsAnIdleAgent(t *testing.T) {
	e := newWaiters(t)
	e.exec("UPDATE runs SET agent_status='unknown' WHERE id='r'")
	e.f.paneErr = errBoom
	e.flush()
	e.f.paneErr = nil
	e.flush()
	if e.typedTexts() != "" || e.f.asked != 2 {
		t.Fatal("an unknown agent may still be booting", e.typedTexts(), e.f.asked)
	}
	e.f.paneIdle = true
	e.flush()
	if e.typedTexts() != "A" || e.scalar("SELECT agent_status FROM runs WHERE id='r'") != "idle" {
		t.Fatal("the first one goes out as soon as the pane is idle", e.typedTexts())
	}
	e.f.paneIdle = false
	e.exec("UPDATE runs SET agent_status='unknown' WHERE id='r'")
	e.flush()
	e.exec("UPDATE turns SET status='completed' WHERE id='q'")
	e.flush()
	if e.typedTexts() != "A" {
		t.Fatal("not idle yet", e.typedTexts())
	}
	e.exec("UPDATE runs SET agent_status='idle' WHERE id='r'")
	e.flush()
	if e.typedTexts() != "A,B" {
		t.Fatal(e.typedTexts())
	}
}

func TestMessagesFromBeforeAndDuringTheRunShareOneLineAndOnlyTheLatterEndWithIt(t *testing.T) {
	e := newWaiters(t)
	e.exec("UPDATE turns SET awaits_start=0, awaits_idle=1 WHERE id='q2'")
	e.flush()
	e.exec("UPDATE turns SET status='completed' WHERE id='q'")
	e.flush()
	if e.typedTexts() != "A,B" {
		t.Fatal(e.typedTexts())
	}
	e.exec("UPDATE turns SET status='queued', run_id=NULL WHERE id='q2'")
	exit(e)
	e.wantFlags("only the one accepted during the run ends with it", "completed/1/0", "failed/0/1", waits)
	if e.notes("q2") != "1" {
		t.Fatal(e.notes("q2"))
	}
}

func TestARetryableNoSendKeepsEveryoneWaitingInOrder(t *testing.T) {
	e := newWaiters(t)
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: "busy", Retry: true}, nil
	}
	e.flush()
	e.wantFlags("put back", waits, waits, waits)
	e.f.deliver = nil
	e.clock.Advance(16 * time.Second)
	e.flush()
	if e.typedTexts() != "A" {
		t.Fatal(e.typedTexts())
	}
}
