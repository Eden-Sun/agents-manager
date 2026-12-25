package start

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestFailedStartsArePausedLongerEachTimeUpToHalfAnHour(t *testing.T) {
	e := newEnv(t, "")
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	bot := e.bot("paced", "claude")
	kicks := 0
	e.svc.spawn = func(context.Context, string, func(context.Context)) { kicks++ }
	kicked := func() bool {
		before := kicks
		e.svc.KickPaced(context.Background(), bot.ID)
		e.svc.starting = map[ports.BotID]bool{}
		return kicks > before
	}
	if !kicked() {
		t.Fatal("no failure, no pause")
	}
	for _, mins := range []time.Duration{3, 6, 12, 24, 30, 30} {
		e.svc.pauseStarts(bot.ID)
		clock.Advance(mins*time.Minute - time.Second)
		if kicked() {
			t.Fatal("too early", mins)
		}
		clock.Advance(time.Second)
		if !kicked() {
			t.Fatal("still paused", mins)
		}
	}
	e.svc.pauseStarts(bot.ID)
	e.svc.Kick(context.Background(), bot.ID)
	e.svc.starting = map[ports.BotID]bool{}
	if kicked() {
		t.Fatal("a kick for a user's message does not lift the pause")
	}
	guard, err := e.svc.d.Locks.LockBot(context.Background(), bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.StartBotLockedWith(context.Background(), bot.ID, ports.StartOpts{})
	guard.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !kicked() {
		t.Fatal("a run that came up lifts the pause")
	}
	e.svc.pauseStarts(bot.ID)
	clock.Advance(3 * time.Minute)
	if !kicked() {
		t.Fatal("the next failure starts from the shortest pause again")
	}
}
