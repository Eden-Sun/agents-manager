package metaautostop

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type rig struct {
	clock   *portstest.FakeClock
	cfg     *portstest.FakeConfigReader
	stopped []ports.BotID
	notices []string
	svc     *Service
}

func newRig(t *testing.T, stopAt string, autoStop bool) *rig {
	t.Helper()
	at, ok := muse.ParseStopAt(stopAt)
	if !ok {
		t.Fatalf("bad stopAt %q", stopAt)
	}
	r := &rig{
		clock: portstest.NewFakeClock(ports.UnixMillis(at.UnixMilli())),
		cfg:   portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, AutoStop: autoStop, StopAt: stopAt}}),
	}
	ember := muse.APIModelID
	plan := "muse-ember-1.1"
	bots := []RunningBot{
		{ID: "bot-meta", Name: "meta會話中", Kind: muse.Kind, Model: &ember},
		{ID: "bot-plan", Name: "plan會話中", Kind: muse.Kind, Model: &plan},
	}
	svc, err := New(Deps{
		Config: r.cfg,
		Clock:  r.clock,
		ListRunning: func(context.Context) ([]RunningBot, error) {
			var live []RunningBot
			for _, b := range bots {
				gone := false
				for _, id := range r.stopped {
					if id == b.ID {
						gone = true
					}
				}
				if !gone {
					live = append(live, b)
				}
			}
			return live, nil
		},
		Stop: func(_ context.Context, id ports.BotID) error {
			r.stopped = append(r.stopped, id)
			return nil
		},
		Notify: func(_ context.Context, at string, _ []RunningBot) error {
			r.notices = append(r.notices, at)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	return r
}

func TestTickStopsMetaBotAtDeadlineOnce(t *testing.T) {
	const stopAt = "2026-12-16T15:59:00+08:00"
	r := newRig(t, stopAt, true)
	r.clock.Advance(-time.Minute)
	r.svc.Tick(context.Background())
	if len(r.stopped) != 0 || len(r.notices) != 0 {
		t.Fatalf("before deadline: stopped=%v notices=%v", r.stopped, r.notices)
	}
	r.clock.Advance(time.Minute)
	r.svc.Tick(context.Background())
	if len(r.stopped) != 1 || r.stopped[0] != "bot-meta" {
		t.Fatalf("at deadline must stop only the meta bot mid-turn, got %v", r.stopped)
	}
	if len(r.notices) != 1 || r.notices[0] != stopAt {
		t.Fatalf("must notify once, got %v", r.notices)
	}
	r.svc.Tick(context.Background())
	if len(r.stopped) != 1 || len(r.notices) != 1 {
		t.Fatalf("second tick must be a no-op, stopped=%v notices=%v", r.stopped, r.notices)
	}
}

func TestTickDaemonDownOverDeadline(t *testing.T) {
	r := newRig(t, "2026-12-16T15:59:00+08:00", true)
	r.clock.Advance(48 * time.Hour)
	r.svc.Tick(context.Background())
	if len(r.stopped) != 1 || r.stopped[0] != "bot-meta" {
		t.Fatalf("first tick after deadline must stop, got %v", r.stopped)
	}
}

func TestTickUntickThenRefire(t *testing.T) {
	const stopAt = "2026-12-16T15:59:00+08:00"
	r := newRig(t, stopAt, true)
	r.svc.Tick(context.Background())
	if len(r.stopped) != 1 {
		t.Fatalf("setup fire failed: %v", r.stopped)
	}
	r.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, AutoStop: false, StopAt: stopAt}})
	r.svc.Tick(context.Background())
	r.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: "2026-12-17T15:59:00+08:00"}})
	r.svc.Tick(context.Background())
	if len(r.notices) != 1 {
		t.Fatalf("moved-forward deadline not yet reached must not refire: %v", r.notices)
	}
	r.clock.Advance(24 * time.Hour)
	r.svc.Tick(context.Background())
	if len(r.notices) != 2 || r.notices[1] != "2026-12-17T15:59:00+08:00" {
		t.Fatalf("new deadline must fire and notify again: %v", r.notices)
	}
}

func TestTickStopsLaunchedMetaBotAfterModelSetWithoutRestart(t *testing.T) {
	const stopAt = "2026-12-16T15:59:00+08:00"
	r := newRig(t, stopAt, true)
	emberReal := muse.APIModelRealID
	r.svc.d.ListRunning = func(context.Context) ([]RunningBot, error) {
		return []RunningBot{
			{ID: "bot-meta", Name: "meta會話中", Kind: muse.Kind, Model: &emberReal, RuntimeModel: &emberReal, Stale: true, State: "starting"},
			{ID: "bot-plan", Name: "plan會話中", Kind: muse.Kind, Model: &emberReal, RuntimeModel: &emberReal, Stale: false, State: "running"},
		}, nil
	}
	r.svc.Tick(context.Background())
	if len(r.stopped) != 1 || r.stopped[0] != "bot-meta" {
		t.Fatalf("launched-meta starting bot must stop, plan ember bot must not: %v", r.stopped)
	}
	r.svc.Tick(context.Background())
	if len(r.stopped) != 2 {
		t.Fatalf("sweep must re-stop on every tick while due, got %v", r.stopped)
	}
	if len(r.notices) != 1 {
		t.Fatalf("notification must latch once, got %v", r.notices)
	}
}

func TestTickUntickedNeverStops(t *testing.T) {
	r := newRig(t, "2026-12-16T15:59:00+08:00", false)
	r.clock.Advance(72 * time.Hour)
	r.svc.Tick(context.Background())
	if len(r.stopped) != 0 || len(r.notices) != 0 {
		t.Fatalf("unticked must never stop: %v %v", r.stopped, r.notices)
	}
}
