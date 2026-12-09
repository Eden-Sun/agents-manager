package events

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type rec struct {
	mu    sync.Mutex
	calls []string
}

func (r *rec) add(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

func (r *rec) has(call string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == call {
			return true
		}
	}
	return false
}

type fbRec struct{ *rec }

func (f fbRec) Disarm(_ context.Context, runID string) { f.add("disarm:%s", runID) }
func (f fbRec) Arm(_ context.Context, runID, bot string) {
	f.add("arm:%s:%s", runID, bot)
}

type queueRec struct{ *rec }

func (q queueRec) FlushQueued(bot ports.BotID) { q.add("flush:%s", bot) }
func (q queueRec) DeferredLive(bot ports.BotID) {
	q.add("deferred:%s", bot)
}

type restartRec struct{ *rec }

func (r restartRec) Schedule(bot string) { r.add("restart:%s", bot) }

type turnRec struct{ *rec }

func (t turnRec) Begin(_ context.Context, run db.Run) { t.add("external:%s", run.ID) }

type drainRec struct{ *rec }

func (d drainRec) DrainCoalesced(_ context.Context, host, bot string) (int, error) {
	d.add("drain:%s:%s", host, bot)
	return 0, nil
}

type blockedRec struct{ *rec }

func (b blockedRec) Observe(_ context.Context, run db.Run) { b.add("observe:%s", run.ID) }
func (b blockedRec) Forget(runID string)                   { b.add("forget-blocked:%s", runID) }

type childRec struct{ *rec }

func (c childRec) OnChildBlocked(run db.Run) { c.add("child:%s", run.ID) }
func (c childRec) Forget(bot string)         { c.add("forget-child:%s", bot) }

type falseRec struct {
	*rec
	settled bool
}

func (f falseRec) SettleFalseBlocked(_ context.Context, run db.Run) (bool, error) {
	f.add("settle:%s", run.ID)
	return f.settled, nil
}

type codexNoticeRec struct{ *rec }

func (c codexNoticeRec) ScheduleCodexNoticeCapture(bot, runID string) {
	c.add("notice:%s:%s", bot, runID)
}

type sessionRec struct{ *rec }

func (s sessionRec) OnIdle(run db.Run) { s.add("session-idle:%s", run.ID) }

func wireReact(e *statusEnv) *rec {
	r := &rec{}
	e.sp.d.Fallback = fbRec{r}
	e.sp.d.Queue = queueRec{r}
	e.sp.d.Restart = restartRec{r}
	e.sp.d.ExternalTurns = turnRec{r}
	e.sp.d.RemoteDrain = drainRec{r}
	e.sp.d.BlockedReasons = blockedRec{r}
	e.sp.d.ChildAlerts = childRec{r}
	e.sp.d.FalseBlocked = falseRec{rec: r}
	e.sp.d.CodexNotice = codexNoticeRec{r}
	e.sp.d.SessionPause = sessionRec{r}
	return r
}

func TestBlockedToIdleWithAnInFlightTurnArmsTheFallback(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "blocked")
	e.store.set(func() { e.store.inFlight["r1"] = true })
	r := wireReact(e)
	e.handle(agentStatusEvent2("p1", "codex", "idle"))
	if !r.has("arm:r1:b1") {
		t.Fatalf("calls = %v; want the fallback armed", r.calls)
	}
	if !r.has("flush:b1") || !r.has("restart:b1") {
		t.Fatalf("calls = %v; want the queue flushed and a restart scheduled", r.calls)
	}
}

func TestWorkingToIdleArmsTheFallbackAndFlushesTheQueue(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	r := wireReact(e)
	e.handle(statusEvent("p1", "idle"))
	if !r.has("arm:r1:b1") || !r.has("deferred:b1") {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestAnIdleTransitionWithoutATurnOnlyFlushesTheQueue(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "unknown")
	r := wireReact(e)
	e.handle(statusEvent("p1", "idle"))
	if r.has("arm:r1:b1") {
		t.Fatalf("calls = %v; no fallback without a turn", r.calls)
	}
	if !r.has("flush:b1") || !r.has("session-idle:r1") {
		t.Fatalf("calls = %v; want the flush and the session pause", r.calls)
	}
}

func TestBlockedTransitionRunsItsHooksAndSettlesAFalseBlockedAfterTheDelay(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	r := wireReact(e)
	e.handle(statusEvent("p1", "blocked"))
	if !r.has("child:r1") {
		t.Fatalf("calls = %v; want the child alert hook", r.calls)
	}
	eventually(t, "the blocked settle to run", func() bool { return r.has("settle:r1") })
	if !r.has("observe:r1") {
		t.Fatalf("calls = %v; want the blocked reason observed before settling", r.calls)
	}
}

func TestLeavingBlockedForgetsItsReasonAndChildAlerts(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "blocked")
	r := wireReact(e)
	e.handle(statusEvent("p1", "working"))
	if !r.has("forget-blocked:r1") || !r.has("forget-child:b1") {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestAGrokBlockedSchedulesTheCodexNotice(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.set(func() { e.store.kind = "grok" })
	e.store.addRun("r1", "b1", "p1", "running", "working")
	r := wireReact(e)
	e.handle(statusEvent("p1", "blocked"))
	if !r.has("notice:b1:r1") {
		t.Fatalf("calls = %v; want the codex notice capture", r.calls)
	}
}

func TestAWorkingToIdleOnARemoteHostDrainsItsBot(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	r := wireReact(e)
	e.sp.Status(context.Background(), "m4p", "s", statusEvent("p1", "idle"))
	if !r.has("drain:m4p:b1") {
		t.Fatalf("calls = %v; want the remote drain", r.calls)
	}
}

func TestALocalWorkingToIdleDoesNotDrain(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	r := wireReact(e)
	e.handle(statusEvent("p1", "idle"))
	for _, c := range r.calls {
		if c == "drain:local:b1" {
			t.Fatalf("calls = %v; a local pane must not drain", r.calls)
		}
	}
}
