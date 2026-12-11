package events

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func globalEvent(event string, data map[string]any) herdr.Event {
	raw, _ := json.Marshal(data)
	return herdr.Event{Event: event, Data: raw}
}

type globalLog struct {
	mu    sync.Mutex
	calls []string
	wants bool
}

func (l *globalLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, s)
}

func (l *globalLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.calls, s)
}

func (l *globalLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.calls
	l.calls = nil
	return out
}

func upDown(up bool) string {
	if up {
		return "up"
	}
	return "down"
}

func newGlobalEnv(t *testing.T) (*Global, *globalLog, *closeEnv) {
	t.Helper()
	env := newCloseEnv(t)
	log := &globalLog{wants: true}
	g, err := NewGlobal(GlobalDeps{
		Close:                 env.h,
		Sessions:              &fakeSessions{session: "s"},
		Tasks:                 env.bg,
		Lifetime:              context.Background(),
		MainConnected:         func(_ context.Context, up bool) { log.add("main:" + upDown(up)) },
		DefaultConnected:      func(_ context.Context, up bool) { log.add("default:" + upDown(up)) },
		SyncDefault:           func(context.Context) error { log.add("sync-default"); return errors.New("ignored") },
		RefreshHerdrVersion:   func(_ context.Context, host string) { log.add("version:" + host) },
		RecoverAfterReconnect: func(_ context.Context, host, session string) { log.add("recover:" + host + "/" + session) },
		ReconcileAndAutostart: func(_ context.Context, host string, autostart bool) {
			log.add("reconcile:" + host + ":autostart=" + upDown(autostart))
		},
		WantsReconcile: func(_ context.Context, host, session string, data map[string]any) bool {
			ws, _ := data["workspace_id"].(string)
			log.add("wants:" + host + "/" + session + "/" + ws)
			return log.wants
		},
		RequestImmediatePass: func(host string) { log.add("pass:" + host) },
	})
	if err != nil {
		t.Fatal(err)
	}
	g.delay = time.Millisecond
	return g, log, env
}

func settled(t *testing.T, env *closeEnv, log *globalLog) []string {
	t.Helper()
	if left := env.bg.WaitFor(5 * time.Second); len(left) != 0 {
		t.Fatalf("background work did not finish: %v", left)
	}
	return log.take()
}

func TestConnectionFlagsFollowTheRoleOfTheSubscription(t *testing.T) {
	t.Parallel()
	g, log, _ := newGlobalEnv(t)
	ctx := context.Background()
	g.SetConnected(ctx, Role{Main: true}, true)
	g.SetConnected(ctx, Role{Default: true}, false)
	g.SetConnected(ctx, Role{}, true)
	g.SetConnected(ctx, Role{Main: true, Default: true}, false)
	want := []string{"main:up", "default:down", "main:down", "default:down"}
	if got := log.take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestEstablishedRunsRecoveryBeforeReconcileAndOnlyForTheMainSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name    string
		host    string
		role    Role
		recover bool
		want    []string
	}{
		{"main, first connect", LocalHost, Role{Main: true}, false, []string{"reconcile:local:autostart=down", "version:local"}},
		{"main, reconnect", LocalHost, Role{Main: true}, true, []string{"recover:local/s", "reconcile:local:autostart=down", "version:local"}},
		{"default session", LocalHost, Role{Default: true}, true, []string{"sync-default"}},
		{"remote host", "far", Role{}, true, []string{"reconcile:far:autostart=up", "version:far"}},
		{"extra local session", LocalHost, Role{}, false, []string{"reconcile:local:autostart=down"}},
	}
	for _, tc := range cases {
		g, log, env := newGlobalEnv(t)
		g.Established(ctx, tc.host, "s", tc.role, tc.recover)
		got := settled(t, env, log)
		var inline, spawned []string
		for _, c := range got {
			if strings.HasPrefix(c, "version:") {
				spawned = append(spawned, c)
			} else {
				inline = append(inline, c)
			}
		}
		if all := append(inline, spawned...); !reflect.DeepEqual(all, tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestAgentDetectionSyncsDefaultOrRequestsAPassOnlyOnTheHostsOwnSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	detected := globalEvent("pane.agent_detected", map[string]any{"pane_id": "p1", "workspace_id": "w1"})

	g, log, env := newGlobalEnv(t)
	g.Handle(ctx, LocalHost, "default", detected)
	if got := settled(t, env, log); !reflect.DeepEqual(got, []string{"sync-default"}) {
		t.Fatalf("default session: got %v", got)
	}
	g.Handle(ctx, LocalHost, "other", detected)
	if got := settled(t, env, log); len(got) != 0 {
		t.Fatalf("a session that is not the host's own must be ignored, got %v", got)
	}
	g.Handle(ctx, "far", "s", detected)
	if got := settled(t, env, log); !reflect.DeepEqual(got, []string{"wants:far/s/w1", "pass:far"}) {
		t.Fatalf("own session: got %v", got)
	}
	log.wants = false
	g.Handle(ctx, "far", "s", detected)
	if got := settled(t, env, log); !reflect.DeepEqual(got, []string{"wants:far/s/w1"}) {
		t.Fatalf("a probe workspace must not request a pass, got %v", got)
	}
}

func TestAPassRequestedAfterDetectionIsDroppedAtShutdown(t *testing.T) {
	t.Parallel()
	g, log, env := newGlobalEnv(t)
	g.delay = time.Hour
	g.Handle(context.Background(), "far", "s", globalEvent("pane.agent_detected", map[string]any{"pane_id": "p1"}))
	env.bg.Stop()
	if got := settled(t, env, log); !reflect.DeepEqual(got, []string{"wants:far/s/"}) {
		t.Fatalf("the delayed pass must stop with the daemon, got %v", got)
	}
}

func TestPaneAndWorkspaceEventsStillReachTheCloseHandler(t *testing.T) {
	t.Parallel()
	g, log, env := newGlobalEnv(t)
	env.store.addRun("r1", "b1", "p1", "w1")
	g.Handle(context.Background(), LocalHost, "s", closeEvent("pane.closed", "pane_id", "p1"))
	settled(t, env, log)
	if got := env.exits.callCount(); got != 1 {
		t.Fatalf("a closed pane must still end its run, got %d exits", got)
	}
}

func TestWorkStartedByAnEventOutlivesTheSubscriptionThatDeliveredIt(t *testing.T) {
	t.Parallel()
	g, log, env := newGlobalEnv(t)
	release := make(chan struct{})
	waited := make(chan time.Duration, 1)
	g.sleep = func(ctx context.Context, d time.Duration) bool {
		waited <- d
		select {
		case <-release:
			return true
		case <-ctx.Done():
			return false
		}
	}
	env.h.delays = fastDelays(100_000, time.Millisecond)
	env.store.addRun("r1", "b1", "p1", "w1")
	env.exits.refused = true
	subscription, drop := context.WithCancel(context.Background())
	g.Handle(subscription, "far", "s", globalEvent("pane.agent_detected", map[string]any{"pane_id": "p9"}))
	g.Handle(subscription, LocalHost, "s", closeEvent("pane.closed", "pane_id", "p1"))
	g.Established(subscription, "far", "s", Role{}, false)
	eventually(t, "the refused pane close to be attempted", func() bool { return env.exits.callCount() >= 1 })
	if d := <-waited; d != g.delay {
		t.Fatalf("the agent-detected pass must wait the reconcile delay %v, waited %v", g.delay, d)
	}
	eventually(t, "the version refresh to run", func() bool { return log.has("version:far") })
	drop()
	first := env.exits.callCount()
	env.exits.mu.Lock()
	env.exits.refused = false
	env.exits.mu.Unlock()
	close(release)
	got := settled(t, env, log)
	if !reflect.DeepEqual(got, []string{"wants:far/s/", "reconcile:far:autostart=up", "version:far", "pass:far"}) && !reflect.DeepEqual(got, []string{"wants:far/s/", "version:far", "reconcile:far:autostart=up", "pass:far"}) {
		t.Fatalf("the delayed pass and the version refresh must survive the dropped subscription, got %v", got)
	}
	if env.exits.callCount() <= first {
		t.Fatalf("the pane close retry must survive the dropped subscription: %d exits before, %d after", first, env.exits.callCount())
	}
}

func TestGlobalHooksRefuseAMissingDependency(t *testing.T) {
	t.Parallel()
	_, _, env := newGlobalEnv(t)
	full := func() GlobalDeps {
		return GlobalDeps{
			Close: env.h, Sessions: &fakeSessions{}, Tasks: env.bg, Lifetime: context.Background(),
			MainConnected: func(context.Context, bool) {}, DefaultConnected: func(context.Context, bool) {},
			SyncDefault:           func(context.Context) error { return nil },
			RefreshHerdrVersion:   func(context.Context, string) {},
			RecoverAfterReconnect: func(context.Context, string, string) {},
			ReconcileAndAutostart: func(context.Context, string, bool) {},
			WantsReconcile:        func(context.Context, string, string, map[string]any) bool { return true },
			RequestImmediatePass:  func(string) {},
		}
	}
	if _, err := NewGlobal(full()); err != nil {
		t.Fatal(err)
	}
	v := reflect.ValueOf(GlobalDeps{})
	for i := 0; i < v.NumField(); i++ {
		d := full()
		f := reflect.ValueOf(&d).Elem().Field(i)
		f.Set(reflect.Zero(f.Type()))
		if _, err := NewGlobal(d); err == nil {
			t.Errorf("NewGlobal must refuse a nil %s", v.Type().Field(i).Name)
		}
	}
}
