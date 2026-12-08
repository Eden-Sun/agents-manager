package keepwarm

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

var _ cacheclock.KeepWarmWindows = (*Windows)(nil)

func (e *env) wantWindow(run string, open, echo bool) {
	e.t.Helper()
	if got, gotEcho := e.windows.WindowOpen(run), e.windows.EchoOpen(run); got != open || gotEcho != echo {
		e.t.Fatalf("window=%v echo=%v, want %v %v", got, gotEcho, open, echo)
	}
}

func TestTheWindowSwallowsStatuslineActivityUntilItSettles(t *testing.T) {
	e := newEnv(t)
	const run = "r"
	e.wantWindow(run, false, false)
	e.windows.Open(run)
	e.wantWindow(run, true, false)
	if e.ledger.OnStatusline(run, ptr(fpA), ptr(fpB), isoAt(epoch)) || e.ledger.StatuslineAt(run) != nil {
		t.Fatal("keep-warm activity counted")
	}
	e.windows.Settle(run, true)
	e.clock.Advance(WindowMin)
	e.windows.Settle(run, false)
	e.wantWindow(run, true, false)
	e.windows.Settle(run, true)
	e.clock.Advance(WindowGrace - time.Second)
	e.wantWindow(run, true, false)
	e.clock.Advance(time.Second)
	e.wantWindow(run, false, true)
	e.clock.Advance(5 * time.Minute)
	if e.ledger.OnStatusline(run, ptr(fpA), ptr(fpB), isoAt(epoch)) {
		t.Fatal("echo counted")
	}
	e.clock.Advance(WindowEcho - 5*time.Minute - time.Second)
	e.wantWindow(run, false, true)
	e.clock.Advance(time.Second)
	e.wantWindow(run, false, false)
	if !e.ledger.OnStatusline(run, ptr(fpB), ptr(fpC), isoAt(epoch)) {
		t.Fatal("real activity ignored")
	}
	e.windows.Settle(run, true)
	if e.windows.has(run) {
		t.Fatal("expired record kept")
	}
	e.windows.Open(run)
	e.clock.Advance(WindowMax)
	e.wantWindow(run, false, true)
	e.windows.Open(run)
	e.wantWindow(run, true, false)
	e.windows.Drop(run)
	e.wantWindow(run, false, false)
}

func TestLedgerRetainRunsAlsoDropsKeepWarmWindows(t *testing.T) {
	e := newEnv(t)
	e.windows.Open("live")
	e.windows.Open("gone")
	e.ledger.RetainRuns([]string{"live"})
	if !e.windows.has("live") || e.windows.has("gone") {
		t.Fatal("retain")
	}
}

func TestRearmInFlightAndSettledKeepWarm(t *testing.T) {
	e := newEnv(t)
	a, arun := e.bot("a", "claude", "working")
	e.turn(a, "kw-in-flight", "keep-warm:x", "in_flight", minAgo(0), "")
	old, oldRun := e.bot("old", "claude", "idle")
	e.turn(old, "kw-old", "keep-warm:y", "completed", minAgo(180), minAgo(120))
	echo, echoRun := e.bot("echo", "claude", "idle")
	e.turn(echo, "kw-echo", "keepalive:z", "completed", minAgo(8), minAgo(5))
	n, err := e.s.RearmWindows(e.ctx)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	e.wantWindow(arun.ID, true, false)
	e.wantWindow(oldRun.ID, false, false)
	e.wantWindow(echoRun.ID, false, true)
}

func TestRearmWarmCompactReceipts(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		name       string
		min        int
		open, echo bool
	}{
		{"c6", 6, true, false},
		{"c11", 11, true, false},
		{"c16", 16, false, true},
		{"c31", 31, false, false},
	} {
		bot, run := e.bot(c.name, "claude", "idle")
		if ok, err := e.s.ClaimWarmCompact(e.ctx, bot.ID, "anchor", run.ID, 111); err != nil || !ok {
			t.Fatal(ok, err)
		}
		e.exec("UPDATE primary_cache_actions SET claimed_at = ? WHERE bot_id = ?", minAgo(c.min), bot.ID)
		if _, err := e.s.RearmWindows(e.ctx); err != nil {
			t.Fatal(err)
		}
		e.wantWindow(run.ID, c.open, c.echo)
	}
}

func TestRunnerThrottlesSingleFlightsAndReleasesAfterPanic(t *testing.T) {
	clock := portstest.NewFakeClock(ports.UnixMillis(epoch.UnixMilli()))
	bg := appstate.NewBackground()
	started, release := make(chan struct{}, 4), make(chan struct{})
	r := NewRunner(clock, bg, bg.Shutdown(), func(context.Context) {
		started <- struct{}{}
		<-release
		panic("boom")
	})
	r.Tick(context.Background())
	<-started
	clock.Advance(TickEvery)
	r.Tick(context.Background())
	close(release)
	bg.Wait()
	if len(started) != 0 {
		t.Fatal("overlapping sweep")
	}
	r.Tick(context.Background())
	bg.Wait()
	if len(started) != 1 {
		t.Fatal("flag not released after panic")
	}
	<-started
	clock.Advance(TickEvery - time.Second)
	r.Tick(context.Background())
	bg.Wait()
	if len(started) != 0 {
		t.Fatal("not throttled")
	}
	bg.Stop()
	clock.Advance(TickEvery)
	r.Tick(context.Background())
	bg.Wait()
	if len(started) != 0 {
		t.Fatal("ticked after shutdown")
	}
}
