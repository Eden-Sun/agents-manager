package cclass

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func h25Calls(f *fakeDue, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == id {
			n++
		}
	}
	return n
}

func TestH25AScheduledBotIsRestartedExactlyOnceAndLaterPatrolsDoNothing(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	id := e.bot("h25-idle")
	e.schedule(id)
	due.set(id, DueOutcome{Kind: DueRestarted})
	out, ok := RunOnce(e.ctx, e.rt, id)
	if !ok || out.Kind != DueRestarted {
		t.Fatalf("first patrol = %v %v, want restarted", out, ok)
	}
	if n := h25Calls(due, id); n != 1 {
		t.Fatalf("restart must be called exactly once, got %d", n)
	}
	if e.scheduled(id) {
		t.Fatal("the flag must be cleared after the restart")
	}
	if _, ok := RunOnce(e.ctx, e.rt, id); ok {
		t.Fatal("a bot whose flag is cleared must not be evaluated again")
	}
	if n := h25Calls(due, id); n != 1 {
		t.Fatalf("a later patrol must not restart it again, restart called %d times", n)
	}
}

func TestH25ACancelledScheduleDoesNotRestartWhenTheBotGoesIdleLater(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	id := e.bot("h25-cancelled")
	e.schedule(id)
	due.set(id, DueOutcome{Kind: DueRestarted})
	if err := db.CancelUpdateRestart(e.ctx, e.rt.Store, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, ok := RunOnce(e.ctx, e.rt, id); ok {
		t.Fatal("a cancelled bot must not be evaluated even once it is idle")
	}
	if n := h25Calls(due, id); n != 0 {
		t.Fatalf("a cancelled bot must not be restarted, restart called %d times", n)
	}
}
