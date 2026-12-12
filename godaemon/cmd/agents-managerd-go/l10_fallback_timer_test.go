package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
)

const l10Screen = "❯ do it\n⏺ all of it is done\n✻ Worked for 5s · done 1:07 AM\n──────\n❯\n"

func l10World(t *testing.T, delivery string) *l12World {
	t.Helper()
	w := l12Core(t, l6Turn)
	l12Exec(t, w.core, "UPDATE turns SET delivery=? WHERE id='t'", delivery)
	l12Exec(t, w.core, "UPDATE runs SET agent_status='working' WHERE id='r'")
	w.pane.edit(func(p *l12Pane) { p.fixed = map[string]string{"%1": l10Screen} })
	return w
}

func l10Status(t *testing.T, w *l12World, status string) {
	t.Helper()
	rt := w.events.runtime
	if rt == nil {
		t.Fatal("the events runtime is not wired")
	}
	data, err := json.Marshal(map[string]any{"pane_id": "%1", "agent_status": status})
	if err != nil {
		t.Fatal(err)
	}
	rt.status.Status(context.Background(), "local", "default", herdr.Event{Event: "pane.agent_status_changed", Data: data})
	l12Want(t, "agent status", l12Rows(t, w.core, "SELECT agent_status FROM runs WHERE id='r'"), status)
}

func l10Idle(t *testing.T, w *l12World) {
	t.Helper()
	before := w.clock.count(poller.FallbackDelay)
	l10Status(t, w, "idle")
	l12Until(t, "the fallback timer runs", func() bool { return w.clock.count(poller.FallbackDelay) == before+1 })
}

func l10Tasks(w *l12World) int {
	n := 0
	for _, name := range w.state.Background.Unfinished() {
		if name == "terminal-fallback" {
			n++
		}
	}
	return n
}

func l10Expire(t *testing.T, w *l12World, d time.Duration, left int) {
	t.Helper()
	w.clock.pass(d)
	l12Until(t, "the timer is done", func() bool { return l10Tasks(w) == left })
}

func TestAnIdlePaneClosesTheTurnThatWasDeliveredWhenTheTimerWasArmed(t *testing.T) {
	w := l10World(t, "ok")
	l10Idle(t, w)
	l10Expire(t, w, poller.FallbackDelay, 0)
	l12Want(t, "turns", l6Turns(t, w), "t completed_fallback ok run=r")
	l12Want(t, "reply", l12Rows(t, w.core, "SELECT content FROM messages WHERE role='assistant'"), "all of it is done")
}

func TestAFallbackTimerLeavesATurnItWasNotArmedForOpen(t *testing.T) {
	for name, tc := range map[string]struct {
		delivery string
		then     string
		want     []string
	}{
		"the armed turn ended and a new one began": {"ok",
			"UPDATE turns SET status='completed', completed_at='2026-12-12T00:00:02.000Z' WHERE id='t'; INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t2','c','r','web','in_flight','ok','do it','2026-12-12T00:00:03.000Z')",
			[]string{"t completed ok run=r", "t2 in_flight ok run=r"}},
		"the turn was only delivered after the timer was armed": {"pending", "UPDATE turns SET delivery='ok' WHERE id='t'", []string{"t in_flight ok run=r"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := l10World(t, tc.delivery)
			l10Idle(t, w)
			l12Exec(t, w.core, tc.then)
			l10Expire(t, w, poller.FallbackDelay, 0)
			l12Want(t, "turns", l6Turns(t, w), tc.want...)
		})
	}
}

func TestAFallbackTimerDoesNothingOnceTheAgentIsBusyAgain(t *testing.T) {
	for _, status := range []string{"working", "blocked"} {
		t.Run(status, func(t *testing.T) {
			w := l10World(t, "ok")
			l10Idle(t, w)
			l12Exec(t, w.core, "UPDATE runs SET agent_status=? WHERE id='r'", status)
			l10Expire(t, w, poller.FallbackDelay, 0)
			l12Want(t, "turns", l6Turns(t, w), "t in_flight ok run=r")
		})
	}
}

func TestOnlyTheNewestFallbackTimerOfARunCloses(t *testing.T) {
	w := l10World(t, "ok")
	l10Idle(t, w)
	w.clock.pass(3 * time.Second)
	l10Status(t, w, "working")
	l10Idle(t, w)
	l10Expire(t, w, 2*time.Second, 1)
	l12Want(t, "turns when the first timer ends", l6Turns(t, w), "t in_flight ok run=r")
	l10Expire(t, w, 3*time.Second, 0)
	l12Want(t, "turns when the second timer ends", l6Turns(t, w), "t completed_fallback ok run=r")
}

func TestAFallbackTimerWaitingForTheBotLockJudgesAfterItGetsIt(t *testing.T) {
	w := l10World(t, "ok")
	l10Idle(t, w)
	guard, err := w.state.BotLocks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	asked, _ := w.locks.counts()
	w.clock.pass(poller.FallbackDelay)
	l12Until(t, "the timer asks for the bot lock", func() bool { n, _ := w.locks.counts(); return n > asked })
	l12Exec(t, w.core, "UPDATE runs SET agent_status='working' WHERE id='r'")
	guard.Unlock()
	l12Until(t, "the timer is done", func() bool { return l10Tasks(w) == 0 })
	l12Want(t, "turns", l6Turns(t, w), "t in_flight ok run=r")
}
