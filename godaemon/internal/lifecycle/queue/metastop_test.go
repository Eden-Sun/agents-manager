package queue

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestMetaAutoStopHoldsQueuedTurnThenUntickFlushes(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1-api' WHERE id='b'")
	cfg := portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00",
	}})
	e.clock.Set(time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC).UnixMilli())
	e.s.d.Config = cfg

	e.flush()
	if e.f.typedCount() != 0 {
		t.Fatal("due meta bot must not receive the queued prompt")
	}
	e.expect("q", "queued/pending/-")

	cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: false, StopAt: "2026-12-16T15:59:00+08:00",
	}})
	e.flush()
	eventually(t, "flush after untick", func() bool { return e.f.typedCount() > 0 })
}

func TestMetaSwitchedModelHoldsQueuedTurn(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id='b'")
	e.exec("UPDATE runs SET runtime_model='claude-opus-4-8' WHERE id='r'")
	e.s.d.Config = portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true}})

	e.flush()
	if e.f.typedCount() != 0 {
		t.Fatal("switched meta bot must not receive the queued prompt")
	}
	e.expect("q", "queued/pending/-")

	e.exec("UPDATE runs SET runtime_model='muse-ember-1.1' WHERE id='r'")
	e.flush()
	eventually(t, "flush after switch back", func() bool { return e.f.typedCount() > 0 })
}

func TestMetaAutoStopDoesNotHoldPlanBot(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1' WHERE id='b'")
	e.s.d.Config = portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00",
	}})
	e.clock.Set(time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC).UnixMilli())

	e.flush()
	eventually(t, "flush plan bot", func() bool { return e.f.typedCount() > 0 })
}
