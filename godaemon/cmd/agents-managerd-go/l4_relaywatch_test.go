package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const l4Text = "please check the failing build"

func l4Relayed(t *testing.T, age time.Duration, composer string) *l12World {
	t.Helper()
	w := l12Core(t, "")
	l4Left(t, w, composer)
	l12Exec(t, w.core, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','r','external','in_flight','ok',?)",
		time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05.000Z"))
	l12Exec(t, w.core, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES ('m','c','t','user',?,'hook','sender','2026-12-12T00:00:01.000Z')", l4Text)
	return w
}

func l4Left(t *testing.T, w *l12World, composer string) {
	t.Helper()
	w.pane.SetPane(ports.HerdrPaneInfo{ID: "%1"})
	w.pane.edit(func(p *l12Pane) { p.composer, p.tail = composer, "✻ Worked for 5s · done 1:07 AM" })
}

func l4Boot(t *testing.T, w *l12World) {
	t.Helper()
	i := slices.IndexFunc(w.recover, func(s step) bool { return s.name == rearmRelayStep })
	if i < 0 {
		t.Fatal("no startup step re-arms the relay watches")
	}
	if err := w.recover[i].run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func l4Reconnect(t *testing.T, w *l12World) {
	t.Helper()
	conns := w.core.hosts.conns
	conns.peers.Reconcile = func(context.Context, string) error { return nil }
	conns.peers.Autostart = func(context.Context, string, bool) {}
	w.state.Startup.SetReady(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	(hostConnHooks{p: conns.peers, c: w.core}).RearmRelay(ctx, hosts.LocalHost)
}

func l4Watches(w *l12World) int {
	n := 0
	for _, name := range w.state.Background.Unfinished() {
		if name == live.RelayTask {
			n++
		}
	}
	return n
}

func l4Turn(t *testing.T, w *l12World) []string {
	t.Helper()
	return l12Rows(t, w.core, "SELECT status||' '||delivery FROM turns WHERE id='t'")
}

func TestARelayedPromptIsWatchedOnceAfterABootAndTwoReconnects(t *testing.T) {
	w := l4Relayed(t, time.Second, l4Text)
	l4Boot(t, w)
	if got := l4Watches(w); got != 1 {
		t.Fatalf("watches after the boot = %d", got)
	}
	l4Reconnect(t, w)
	l4Reconnect(t, w)
	if got := l4Watches(w); got != 1 {
		t.Fatalf("watches after two reconnects = %d", got)
	}
	l12Until(t, "the Enter is sent again", func() bool { return len(w.pane.got()) > 0 })
	l12Exec(t, w.core, "UPDATE runs SET agent_status='working' WHERE id='r'")
	l12Until(t, "the watch ends once the agent works", func() bool { return l4Watches(w) == 0 })
	l12Want(t, "sent", w.pane.got(), l4Text)
}

func TestAHostReconnectAloneRearmsTheWatchForTheLifeOfTheDaemon(t *testing.T) {
	w := l4Relayed(t, time.Second, l4Text)
	l4Reconnect(t, w)
	l12Until(t, "the Enter is sent again after the connection's own context ended", func() bool { return len(w.pane.got()) == 1 })
	l12Want(t, "sent", w.pane.got(), l4Text)
}

func TestAShutdownEndsTheWatchAndTheNextDaemonTakesItUpWithTheSameDeadline(t *testing.T) {
	w := l4Relayed(t, live.GiveUpAfter-8*time.Second, "")
	l4Boot(t, w)
	if got := l4Watches(w); got != 1 {
		t.Fatalf("watches = %d", got)
	}
	l12Stop(t, w)
	l12Want(t, "turn after the shutdown", l4Turn(t, w), "in_flight ok")

	next := l12Restart(t, w)
	l4Left(t, next, "")
	began := time.Now()
	l4Boot(t, next)
	l12Until(t, "the original deadline passes", func() bool { return l4Turn(t, next)[0] != "in_flight ok" })
	if took := time.Since(began); took > live.GiveUpAfter/2 {
		t.Fatalf("the deadline was counted from the restart: %s", took)
	}
	l12Want(t, "turn", l4Turn(t, next), "failed failed")
	l12Want(t, "sent", next.pane.got())
}

func TestARelayedPromptPastItsDeadlineOnlyGetsItsEnterAndIsNotFailed(t *testing.T) {
	w := l4Relayed(t, 10*time.Minute, l4Text)
	l4Boot(t, w)
	l12Until(t, "the Enter is sent again", func() bool { return len(w.pane.got()) == 1 })
	l12Until(t, "the empty composer is looked at twice more", func() bool {
		looks := 0
		for _, c := range w.pane.CallsSnapshot() {
			if c.Method == "pane.get" {
				looks++
			}
		}
		return looks >= 6
	})
	l12Want(t, "turn", l4Turn(t, w), "in_flight ok")
	l12Want(t, "notes", l12Rows(t, w.core, "SELECT content FROM messages WHERE role='system'"))
}
