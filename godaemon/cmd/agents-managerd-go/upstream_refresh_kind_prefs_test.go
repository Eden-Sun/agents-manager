package main

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
)

func TestAKindPrefsChangeRefreshesTheUpstreamSnapshotAndOtherEventsDoNot(t *testing.T) {
	c := shadowCore(t, nil)
	if c.events.runtime == nil || c.events.runtime.upstream == nil {
		t.Fatal("the shadow assembly must build the upstream runner")
	}
	var run func(context.Context)
	for _, l := range c.loops {
		if l.name == "upstream-refresh" {
			run = l.run
		}
	}
	if run == nil {
		t.Fatal("the upstream-refresh loop must be registered")
	}
	refreshed := make(chan struct{}, 8)
	up := c.events.runtime.upstream
	auto := up.AutoKinds
	up.AutoKinds = func(ctx context.Context) []string {
		refreshed <- struct{}{}
		return auto(ctx)
	}
	before := c.bus.Listeners()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(5 * time.Second)
	for c.bus.Listeners() == before {
		if time.Now().After(deadline) {
			t.Fatal("the upstream-refresh loop never subscribed to the bus")
		}
		time.Sleep(5 * time.Millisecond)
	}
	kindPrefs := map[string]any{"host": "local", "kind": "grok", "disabled": true}
	wait := func(why string) {
		t.Helper()
		select {
		case <-refreshed:
		case <-time.After(10 * time.Second):
			t.Fatal(why)
		}
	}
	if err := c.bus.Emit(ctx, eventbus.KindKindPrefsChanged, kindPrefs); err != nil {
		t.Fatal(err)
	}
	wait("kind_prefs_changed must refresh the upstream snapshot, as Rust's refresh_now after the kind prefs write")
	if err := c.bus.Emit(ctx, eventbus.KindIdentityPrefsChanged, map[string]any{"host": "local", "kind": "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := c.bus.Emit(ctx, eventbus.KindKindPrefsChanged, kindPrefs); err != nil {
		t.Fatal(err)
	}
	wait("a second kind_prefs_changed must refresh again")
	time.Sleep(300 * time.Millisecond)
	if n := len(refreshed); n != 0 {
		t.Fatalf("only kind_prefs_changed refreshes, got %d extra refreshes", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop must stop with its context")
	}
}
