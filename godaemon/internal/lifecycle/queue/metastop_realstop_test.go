package queue

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/metaautostop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type metaStopEvents struct{}

func (metaStopEvents) EmitTurn(context.Context, ports.TurnID)                    {}
func (metaStopEvents) EmitMessageAdded(context.Context, ports.BotID, db.Message) {}

type metaStopStatus struct{}

func (metaStopStatus) BotStatusChanged(context.Context, ports.BotID) error { return nil }

type metaStopWatches struct{}

func (metaStopWatches) Unwatch(messages.PaneKey) {}

type metaStopHosts struct{}

func (metaStopHosts) PortMode() ports.Mode { return ports.ModeLive }
func (metaStopHosts) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host}, nil
}
func (metaStopHosts) SessionForBot(context.Context, ports.BotID, ports.HostID) (*ports.SessionID, error) {
	s := ports.SessionID("s")
	return &s, nil
}
func (metaStopHosts) SessionForRun(context.Context, ports.RunID) (*ports.SessionID, error) {
	s := ports.SessionID("s")
	return &s, nil
}
func (metaStopHosts) IsConnected(context.Context, ports.HostFence, ports.SessionID) (bool, error) {
	return true, nil
}
func (metaStopHosts) RunIfCurrent(_ context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(context.Background())
}

type metaStopRuntime struct{}

func (metaStopRuntime) RefuseHandedOff(context.Context, ports.BotID) error         { return nil }
func (metaStopRuntime) RefreshBackgroundJobs(context.Context, db.Run, string) bool { return false }
func (metaStopRuntime) BackgroundJobsCount(ports.RunID) (uint32, bool)             { return 0, false }
func (metaStopRuntime) StopPreview(context.Context, ports.BotID, *ports.HostFence) bool {
	return false
}
func (metaStopRuntime) RestartInProgress(ports.BotID) bool                { return false }
func (metaStopRuntime) CancelAPIErrorNudge(ports.BotID)                   {}
func (metaStopRuntime) ReconcileHost(context.Context, ports.HostID) error { return nil }

type metaStopTurns struct{}

func (metaStopTurns) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error) { return nil, nil }
func (metaStopTurns) CodexPartialReply(string, []string) (string, bool)             { return "", false }
func (metaStopTurns) RecordDelivery(context.Context, ports.BotID, ports.TurnID, stop.DeliveryRecord, string) {
}
func (metaStopTurns) RestoreAgyEcho(context.Context, ports.HostFence, ports.SessionID, string) {}
func (metaStopTurns) ClearAgyBusy(context.Context, ports.RunID) error                          { return nil }
func (metaStopTurns) ClearAgyBusyForFailedTurn(context.Context, ports.RunID) error             { return nil }
func (metaStopTurns) ObserveIdle(ports.RunID, string)                                          {}
func (metaStopTurns) IdleFor(ports.RunID) (time.Duration, bool)                                { return 0, false }
func (metaStopTurns) LocalTranscriptAllowed(context.Context, db.Bot, string) bool              { return false }
func (metaStopTurns) CodexInterruptedAfter(context.Context, db.Bot, db.Run, []string) bool {
	return false
}

type metaStopAPI struct{}

func (metaStopAPI) RecoveryReady() bool { return false }
func (metaStopAPI) BeginStop(context.Context, stop.APIRunKey, stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	return stop.APIBeginStopResult{}, nil
}
func (metaStopAPI) StopProof(context.Context, stop.APIRunKey) (stop.APIRunKey, error) {
	return stop.APIRunKey{}, nil
}
func (metaStopAPI) CancelAndJoin(context.Context, stop.APITurnKey) error { return nil }
func (metaStopAPI) InterruptTurn(context.Context, stop.APITurnKey) (bool, error) {
	return false, nil
}
func (metaStopAPI) RecoverUnknown(context.Context, ports.RunID) error { return nil }

type metaStopTranscripts struct{}

func (metaStopTranscripts) PortMode() ports.Mode { return ports.ModeLive }
func (metaStopTranscripts) LocalCodexRolloutPath(context.Context, ports.BotID, ports.SessionID) (string, bool, error) {
	return "", false, nil
}
func (metaStopTranscripts) RemoteCodexRolloutRead(context.Context, ports.RunID, ports.BotID, ports.SessionID, *uint64, uint64) (*ports.RemoteRollout, bool, error) {
	return nil, false, nil
}
func (metaStopTranscripts) ReadSessionTranscript(context.Context, ports.BotID, string, ports.SessionID, *uint64, uint64) (*ports.TranscriptChunk, bool, error) {
	return nil, false, nil
}

func TestMetaAutoStopRealStopBotKeepsQueuedThenSendsAfterRestart(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1-api' WHERE id='b'")
	e.exec("UPDATE runs SET runtime_model='muse-ember-1.1' WHERE id='r'")
	cfg := portstest.NewFakeConfigReader(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00",
	}})
	e.clock.Set(time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC).UnixMilli())
	e.s.d.Config = cfg

	stopSvc, err := stop.New(stop.Deps{
		Store: e.store, Locks: e.locks, Herdr: portstest.NewFakeHerdrPort(portstest.NewCallLog()),
		Hosts: metaStopHosts{}, Clock: e.clock, Tasks: e.tasks, FS: localfs.New(),
		Transcripts: metaStopTranscripts{}, Events: metaStopEvents{}, Status: metaStopStatus{},
		Watches: metaStopWatches{}, Queue: e.s, Runtime: metaStopRuntime{}, Turns: metaStopTurns{},
		API: metaStopAPI{},
	})
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	svc, err := metaautostop.New(metaautostop.Deps{
		Store:  e.store,
		Config: cfg,
		Clock:  e.clock,
		Stop: func(ctx context.Context, id ports.BotID) error {
			_, err := stopSvc.StopBot(ctx, id)
			return err
		},
		Notify: func(context.Context, string, []metaautostop.RunningBot) error { notices++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Tick(context.Background())
	}()
	eventually(t, "real StopBot tick", func() bool {
		select {
		case <-done:
			return true
		default:
			e.clock.Advance(time.Second)
			return false
		}
	})
	if notices != 1 {
		t.Fatalf("must notify once, got %d", notices)
	}
	var state string
	if err := e.raw.QueryRow("SELECT state FROM runs WHERE id='r'").Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state == "running" || state == "starting" {
		t.Fatalf("run must be stopped by the real StopBot, state=%s", state)
	}
	if e.f.typedCount() != 0 {
		t.Fatal("nothing must be typed to the stopped bot")
	}
	e.expect("q", "queued/pending/-")

	cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, AutoStop: true, StopAt: "2027-01-01T00:00:00+08:00",
	}})
	e.exec("UPDATE runs SET state='running' WHERE id='r'")
	e.flush()
	eventually(t, "queued prompt sent after restart", func() bool { return e.f.typedCount() > 0 })
}
