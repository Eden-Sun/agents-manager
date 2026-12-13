package events

import (
	"context"
	"testing"
)

func (r *Registry) liveCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.live)
}

func TestWorkThatEndedLeavesNothingInTheLiveSet(t *testing.T) {
	r := NewRegistry()
	r.StartGlobal(context.Background(), LocalHost, "short", func(context.Context) {})
	r.StartGlobal(context.Background(), "m4p", "stopped", func(ctx context.Context) { <-ctx.Done() })
	r.StopGlobal("m4p", "stopped")
	for _, pane := range []string{"p1", "p2", "p3"} {
		key := PaneKey{Host: LocalHost, Session: "s", Pane: pane}
		r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: &fakeSessions{hasClient: false, session: "s"}, Hooks: newRecHooks()})
	}
	held := PaneKey{Host: LocalHost, Session: "s", Pane: "held"}
	gate := newExitGate()
	close(gate.release)
	r.WatchPane(context.Background(), PaneWatch{Key: held, Sessions: &gatedSessions{gate: gate}, Hooks: newRecHooks()})
	eventually(t, "every finished global loop and pane watcher to leave the live set", func() bool { return r.liveCount() == 1 })
	r.Unwatch(held)
	eventually(t, "the unwatched pane watcher to leave the live set once it returns", func() bool { return r.liveCount() == 0 })
}
