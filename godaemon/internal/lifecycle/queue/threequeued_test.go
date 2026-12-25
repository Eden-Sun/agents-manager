package queue

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func newThree(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.exec("UPDATE turns SET awaits_idle=1, prompt_text='A' WHERE id='q'")
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, awaits_idle, created_at) VALUES ('q3','c','web','queued','pending','C',1,'2026-01-01T00:00:02.000Z'),('q2','c','web','queued','pending','B',1,'2026-01-01T00:00:01.000Z')")
	e.f.autoFlush = true
	return e
}

func (e *env) typedTexts() string {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return strings.Join(e.f.typed, ",")
}

func (e *env) finish(id string) {
	e.t.Helper()
	e.exec("UPDATE turns SET status='completed', completed_at='2026-01-02T00:00:00.000Z' WHERE id=?", id)
	e.m.EmitTurn(context.Background(), id)
}

func (e *env) waitTyped(want string) {
	e.t.Helper()
	eventually(e.t, "typed "+want, func() bool { return e.typedTexts() == want })
}

func (e *env) notes(id string) string {
	return e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system'", id)
}

func TestThreeQueuedMessagesGoOneTurnAtATimeInOrder(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "agy", "muse", "muse-claude"} {
		t.Run(kind, func(t *testing.T) {
			e := newThree(t)
			e.exec("UPDATE bots SET kind=? WHERE id='b'", kind)
			e.s.ScheduleFlushQueued("b")
			e.waitTyped("A")
			e.flush()
			e.waitTyped("A")
			e.expect("q2", "queued/pending/-")
			e.finish("q")
			e.waitTyped("A,B")
			e.finish("q2")
			e.waitTyped("A,B,C")
			e.finish("q3")
			e.tasks.Wait()
			e.waitTyped("A,B,C")
		})
	}
}

func TestLaterMessagesWaitBehindAHeadThatRetriesLater(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET next_flush_at=? WHERE id='q'", isoAt(e.clock.Now().Add(40*time.Second)))
	e.flush()
	if left := e.expectTimer(); left < 39*time.Second || left > 40*time.Second || e.typedTexts() != "" {
		t.Fatal(left, e.typedTexts())
	}
	e.clock.Advance(41 * time.Second)
	e.waitTyped("A")
}

func TestLaterMessagesWaitBehindAHeadThatHasNoQuota(t *testing.T) {
	e := newThree(t)
	e.f.hits[""] = &quota.LimitHit{Message: "limit", Until: ptr(isoAt(e.clock.Now().Add(20 * time.Second))), At: db.Now()}
	e.flush()
	e.expectTimer()
	if e.typedTexts() != "" || e.scalar("SELECT COUNT(*) FROM turns WHERE quota_hold IS NOT NULL") != "1" {
		t.Fatal("only the head is held", e.typedTexts())
	}
	delete(e.f.hits, "")
	e.clock.Advance(21 * time.Second)
	e.waitTyped("A")
}

func TestWithdrawingTheHeldHeadLetsTheNextOneGo(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET next_flush_at=? WHERE id='q'", isoAt(e.clock.Now().Add(300*time.Second)))
	e.flush()
	if ok, err := e.s.RevokeQueuedTurn(context.Background(), "q", "撤回"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.waitTyped("B")
	e.expect("q3", "queued/pending/-")
}

func TestWithdrawingTheMiddleOneKeepsTheOthersInOrder(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE runs SET agent_status='working'")
	if ok, err := e.s.RevokeQueuedTurn(context.Background(), "q2", "撤回"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.tasks.Wait()
	e.exec("UPDATE runs SET agent_status='idle'")
	e.s.ScheduleFlushQueued("b")
	e.waitTyped("A")
	e.finish("q")
	e.waitTyped("A,C")
}

func TestAPutBackKeepsItsPlaceWithThreeOthersQueued(t *testing.T) {
	e := newThree(t)
	fails := 1
	e.f.deliver = func(string, bool) (Delivered, error) {
		if fails > 0 {
			fails--
			e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, awaits_idle, created_at) VALUES ('q4','c','web','queued','pending','D',1,'2026-01-01T00:00:03.000Z')")
			return Delivered{Kind: NotAttempted, Reason: "busy", Retry: true}, nil
		}
		return Delivered{Kind: Submitted}, nil
	}
	e.flush()
	e.expect("q", "queued/pending/-")
	if n := e.scalar("SELECT COUNT(*) FROM turns WHERE status='queued'"); n != "4" {
		t.Fatal(n)
	}
	e.clock.Advance(16 * time.Second)
	e.waitTyped("A")
	for _, step := range [][2]string{{"q", "A,B"}, {"q2", "A,B,C"}, {"q3", "A,B,C,D"}} {
		e.finish(step[0])
		e.waitTyped(step[1])
	}
}

func TestARestartWithThreeQueuedSendsThemOnceEachInOrder(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET next_flush_at=? WHERE id='q'", isoAt(e.clock.Now().Add(30*time.Second)))
	e.restart("boot-2")
	if n, err := e.s.RearmRetries(context.Background()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	e.clock.Advance(time.Millisecond)
	eventually(t, "head's own timer", func() bool { left, ok := e.timerLeft(); return ok && left > 20*time.Second })
	if e.typedTexts() != "" {
		t.Fatal("a later message overtook the head", e.typedTexts())
	}
	e.clock.Advance(31 * time.Second)
	e.waitTyped("A")
	e.finish("q")
	e.waitTyped("A,B")
	e.finish("q2")
	e.waitTyped("A,B,C")
}

func TestARunExitRevokesEveryQueuedMessageWithOneNoteEach(t *testing.T) {
	e := newThree(t)
	if got, _ := exit(e); got != ExitRecorded {
		t.Fatal(got)
	}
	e.tasks.Wait()
	for _, id := range []string{"q", "q2", "q3"} {
		e.expect(id, "failed/failed/-")
		if n := e.notes(id); n != "1" {
			t.Fatal(id, n)
		}
	}
	if e.typedTexts() != "" {
		t.Fatal(e.typedTexts())
	}
}

func TestADeletedBotLosesEveryQueuedMessageWithOneNoteEach(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE bots SET deleted_at='t'")
	e.s.ScheduleFlushQueued("b")
	eventually(t, "all revoked", func() bool { return e.scalar("SELECT COUNT(*) FROM turns WHERE status='queued'") == "0" })
	e.tasks.Wait()
	for _, id := range []string{"q", "q2", "q3"} {
		if n := e.notes(id); n != "1" {
			t.Fatal(id, n)
		}
	}
}

func TestAStopWithdrawsEveryMessageWaitingForTheStartInOrder(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET awaits_start=1, awaits_idle=0")
	var got []stop.Withdrawn
	if err := e.store.Write(context.Background(), func(q db.CoreConn) (err error) {
		got, err = e.s.WithdrawWaitingTx(context.Background(), q, "b")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(got))
	for i, w := range got {
		ids[i] = w.TurnID
	}
	if !slices.Equal(ids, []string{"q", "q2", "q3"}) || e.notes("q3") != "1" {
		t.Fatal(ids)
	}
}

func TestOnceTheFirstWaitingMessageIsSentTheRestWaitForIdleLikeAnyOther(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET awaits_start=1, awaits_idle=0, start_error='old'")
	calls := 0
	e.f.deliver = func(string, bool) (Delivered, error) {
		if calls++; calls == 1 {
			return Delivered{Kind: NotAttempted, Reason: "not ready", Retry: true}, nil
		}
		return Delivered{Kind: Submitted}, nil
	}
	flags := func(id string) string {
		return e.scalar("SELECT awaits_start || '/' || awaits_idle || '/' || IFNULL(start_error,'-') FROM turns WHERE id=?", id)
	}
	e.flush()
	if flags("q") != "1/0/old" || flags("q2") != "1/0/old" {
		t.Fatal("nothing was sent yet", flags("q"), flags("q2"))
	}
	e.clock.Advance(16 * time.Second)
	e.waitTyped("A")
	eventually(t, "the rest", func() bool { return flags("q2") == "0/1/-" && flags("q3") == "0/1/-" })
	e.finish("q")
	e.waitTyped("A,B")
}

func TestAHeadThatRunsOutOfRetriesLetsTheNextOneGo(t *testing.T) {
	e := newThree(t)
	e.exec("UPDATE turns SET status='in_flight', run_id='r', flush_retries=? WHERE id='q'", RetryLimit)
	if err := e.s.PutBack(context.Background(), "b", "c", "q", "busy", ""); err != nil {
		t.Fatal(err)
	}
	e.expect("q", "failed/failed/r")
	e.m.EmitTurn(context.Background(), "q")
	e.waitTyped("B")
}
