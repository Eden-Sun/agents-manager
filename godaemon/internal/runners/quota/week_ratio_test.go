package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type tickClock struct {
	ports.Clock
	asked chan time.Duration
	tick  chan time.Time
}

func (c tickClock) After(d time.Duration) <-chan time.Time {
	c.asked <- d
	return c.tick
}

func TestTheWeekRatioIsRefreshedAtOnceAndOnEveryTick(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	clock := tickClock{asked: make(chan time.Duration), tick: make(chan time.Time)}
	runs, done := 0, make(chan struct{})
	go func() {
		defer close(done)
		RunWeekRatioTicker(ctx, clock, 10*time.Minute, func(context.Context) error {
			runs++
			return errors.New("one failure must not end the loop")
		})
	}()
	if d := <-clock.asked; d != 10*time.Minute || runs != 1 {
		t.Fatalf("waits %v after %d runs", d, runs)
	}
	clock.tick <- time.Time{}
	<-clock.asked
	cancel()
	<-done
	if runs != 2 {
		t.Fatalf("%d runs", runs)
	}
}
