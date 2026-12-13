package metaautostop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const storeSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('live','p','live','muse','m','t1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('stale','p','stale','codex','t2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('ended','p','ended','codex','t3','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('gone','p','gone','codex','t4','t','t');
INSERT INTO runs (id, bot_id, state, started_at, runtime_model) VALUES ('r1','live','running','t','rm');
INSERT INTO runs (id, bot_id, state, started_at, launch_rev) VALUES ('r2','stale','stopping','t','old-rev');
INSERT INTO runs (id, bot_id, state, started_at) VALUES ('r3','ended','exited','t');
INSERT INTO runs (id, bot_id, state, started_at) VALUES ('r4','gone','running','t');
`

func TestListRunningBotsReadsLiveRunsOfKeptBots(t *testing.T) {
	store, _ := testdb.ShadowStore(t, storeSeed)
	bots, err := ListRunningBots(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	got := map[ports.BotID]RunningBot{}
	for _, b := range bots {
		got[b.ID] = b
	}
	if len(got) != 2 {
		t.Fatalf("bots = %+v", bots)
	}
	live := got["live"]
	if live.Name != "live" || live.Kind != "muse" || live.State != "running" || live.Model == nil || *live.Model != "m" ||
		live.RuntimeModel == nil || *live.RuntimeModel != "rm" || live.Stale {
		t.Fatalf("live = %+v", live)
	}
	if s := got["stale"]; s.State != "stopping" || !s.Stale {
		t.Fatalf("a run launched from another config must read as stale: %+v", s)
	}
}

func TestNotifyStoppedQueuesOneAlertPerDeadline(t *testing.T) {
	store, _ := testdb.ShadowStore(t, storeSeed)
	ctx := context.Background()
	const at = "2026-12-16T15:59:00+08:00"
	stopped := []RunningBot{{ID: "a", Name: "甲"}, {ID: "b", Name: "乙"}}
	if err := NotifyStopped(ctx, store, at, stopped); err != nil {
		t.Fatal(err)
	}
	if err := NotifyStopped(ctx, store, at, stopped); err != nil {
		t.Fatal(err)
	}
	var keys, payloads []string
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT event_key, payload_json FROM supervisor_inbox WHERE kind = 'ops_alert'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, p string
			if err := rows.Scan(&k, &p); err != nil {
				return err
			}
			keys, payloads = append(keys, k), append(payloads, p)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != AlertKey(at) {
		t.Fatalf("alerts = %v", keys)
	}
	if !strings.Contains(payloads[0], "甲、乙") || !strings.Contains(payloads[0], `"bot_id":"a"`) || !strings.Contains(payloads[0], `"stop_at":"`+at+`"`) {
		t.Fatalf("payload = %s", payloads[0])
	}
}

func TestNewNeedsAStoreOnlyForTheDefaultListAndNotify(t *testing.T) {
	clock := portstest.NewFakeClock(0)
	cfg := portstest.NewFakeConfigReader(ports.ConfigSnapshot{})
	stop := func(context.Context, ports.BotID) error { return nil }
	list := func(context.Context) ([]RunningBot, error) { return nil, nil }
	notify := func(context.Context, string, []RunningBot) error { return nil }
	if _, err := New(Deps{Config: cfg, Clock: clock}); !errors.Is(err, ErrMissingDeps) {
		t.Fatalf("missing Stop: %v", err)
	}
	if _, err := New(Deps{Config: cfg, Clock: clock, Stop: stop, Notify: notify}); !errors.Is(err, ErrMissingDeps) {
		t.Fatalf("missing ListRunning and Store: %v", err)
	}
	if _, err := New(Deps{Config: cfg, Clock: clock, Stop: stop, ListRunning: list}); !errors.Is(err, ErrMissingDeps) {
		t.Fatalf("missing Notify and Store: %v", err)
	}
	if _, err := New(Deps{Config: cfg, Clock: clock, Stop: stop, ListRunning: list, Notify: notify}); err != nil {
		t.Fatal(err)
	}
}

func TestTickRetriesTheNoticeUntilEveryStopAndTheNoticeSucceed(t *testing.T) {
	const stopAt = "2026-12-16T15:59:00+08:00"
	r := newRig(t, stopAt, true)
	ember := muse.APIModelID
	r.svc.d.ListRunning = func(context.Context) ([]RunningBot, error) {
		return []RunningBot{
			{ID: "bot-meta", Kind: muse.Kind, Model: &ember},
			{ID: "bot-meta", Kind: muse.Kind, Model: &ember},
		}, nil
	}
	failStop, failNotify := true, true
	var stops int
	r.svc.d.Stop = func(context.Context, ports.BotID) error {
		stops++
		if failStop {
			return errors.New("pane busy")
		}
		return nil
	}
	r.svc.d.Notify = func(_ context.Context, at string, _ []RunningBot) error {
		if failNotify {
			return errors.New("db locked")
		}
		r.notices = append(r.notices, at)
		return nil
	}
	ctx := context.Background()
	r.svc.Tick(ctx)
	if stops != 1 || len(r.notices) != 0 {
		t.Fatalf("a duplicate row was stopped twice or a failed stop was announced: stops=%d notices=%v", stops, r.notices)
	}
	failStop = false
	r.svc.Tick(ctx)
	if len(r.notices) != 0 {
		t.Fatalf("notices = %v", r.notices)
	}
	failNotify = false
	r.svc.Tick(ctx)
	r.svc.Tick(ctx)
	if len(r.notices) != 1 || r.notices[0] != stopAt {
		t.Fatalf("a failed notice must be retried exactly until it goes out: %v", r.notices)
	}
}

func TestTickSkipsARoundWhenConfigOrBotsAreUnreadable(t *testing.T) {
	r := newRig(t, "2026-12-16T15:59:00+08:00", true)
	r.svc.d.ListRunning = func(context.Context) ([]RunningBot, error) { return nil, errors.New("db down") }
	r.svc.Tick(context.Background())
	if len(r.stopped) != 0 || len(r.notices) != 0 {
		t.Fatalf("acted without a bot list: %v %v", r.stopped, r.notices)
	}
	r.cfg.SetError(errors.New("config unreadable"))
	r.svc.Tick(context.Background())
	if len(r.notices) != 0 {
		t.Fatalf("acted without config: %v", r.notices)
	}
}

func TestRunTicksOnTheClockUntilCancelled(t *testing.T) {
	const stopAt = "2026-12-16T15:59:00+08:00"
	r := newRig(t, stopAt, false)
	ticks := make(chan struct{}, 8)
	inner := r.svc.d.ListRunning
	r.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: stopAt}})
	r.svc.d.ListRunning = func(ctx context.Context) ([]RunningBot, error) {
		ticks <- struct{}{}
		return inner(ctx)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.svc.Run(ctx)
		close(done)
	}()
	<-ticks
	r.clock.BlockUntilWaiters(1)
	r.clock.Advance(tickEvery - time.Second)
	select {
	case <-ticks:
		t.Fatal("ticked before the interval")
	default:
	}
	r.clock.Advance(time.Second)
	<-ticks
	r.clock.BlockUntilWaiters(1)
	cancel()
	<-done
}
