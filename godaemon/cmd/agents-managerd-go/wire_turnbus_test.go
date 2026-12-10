package main

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
)

func TestCoreOwnsOneTurnBusThatEverySubscriberShares(t *testing.T) {
	c := shadowCore(t, nil)
	if c.turns == nil {
		t.Fatal("buildCore must build the turn bus")
	}
	a, b := c.turns.Subscribe(), c.turns.Subscribe()
	c.turns.Send(eventbus.TurnEvent{TurnID: "t1"})
	for i, r := range []*eventbus.Receiver[eventbus.TurnEvent]{a, b} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ev, err := r.Recv(ctx)
		cancel()
		if err != nil || ev.TurnID != "t1" {
			t.Fatalf("subscriber %d never saw the event on the shared bus: %+v %v", i, ev, err)
		}
		r.Close()
	}
	if other := shadowCore(t, nil); other.turns == c.turns {
		t.Fatal("each core builds its own bus; sharing across cores means a package-level singleton crept in")
	}
}
