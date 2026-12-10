package quota

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func periodicClock() *portstest.FakeClock {
	return portstest.NewFakeClock(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli())
}

func TestAPeriodicLoopWaitsItsFirstDelayThenTicksEveryIntervalAndStopsOnCancel(t *testing.T) {
	clock := periodicClock()
	ticks := make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runPeriodic(ctx, clock, time.Minute, 20*time.Second, func(context.Context) { ticks <- struct{}{} })
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(19 * time.Second)
	select {
	case <-ticks:
		t.Fatal("第一拍要等 first delay")
	default:
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	<-ticks
	clock.AdvanceWithWaiters(59*time.Second, 1)
	select {
	case <-ticks:
		t.Fatal("之後每一拍隔 every")
	default:
	}
	clock.AdvanceWithWaiters(time.Second, 1)
	<-ticks
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("關機要能取消並 join")
	}
}

type staticHosts []string

func (h staticHosts) PollableHosts(context.Context) []string { return h }

func TestTheKickstartLoopTicksEveryMinuteStartingAfterAMinute(t *testing.T) {
	l := NewAgyKickstartLoop(nil, staticHosts{"local"}, periodicClock())
	if l.Clock == nil || AgyKickstartLoopName != "agy-kickstart" || KickTick != time.Minute {
		t.Fatal("spawn_periodic(\"agy 7d kickstart\", TICK, TICK)")
	}
}
