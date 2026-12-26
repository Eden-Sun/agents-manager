package schedules_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var (
	_ schedules.EventEmitter    = (*eventbus.Bus)(nil)
	_ schedules.QueueOps        = (*lcq.Service)(nil)
	_ schedules.TurnEmitter     = (*messages.Service)(nil)
	_ schedules.PromptPublisher = (*prompt.Prompts)(nil)
	_ schedules.Spawner         = (*appstate.Background)(nil)
)

func TestNewLiveHostRefusesEveryMissingDependency(t *testing.T) {
	full, _ := schedulestest.Deps(context.Background())
	if _, err := schedules.NewLiveHost(full); err != nil {
		t.Fatal(err)
	}
	if _, err := schedules.NewLiveHost(schedules.LiveDeps{}); err == nil || !strings.Contains(err.Error(), "Maintenance") || !strings.Contains(err.Error(), "Life") {
		t.Fatalf("empty deps: %v", err)
	}
	var typedNil *lcq.Service
	d := full
	d.Queue = typedNil
	if missing := d.Missing(); !slices.Equal(missing, []string{"Queue"}) {
		t.Fatalf("typed nil must count as missing: %v", missing)
	}
}

func TestLiveHostForwardsEveryCallToItsService(t *testing.T) {
	d, rec := schedulestest.Deps(context.Background())
	rec.RunID = "r9"
	h, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if h.BotLock() != d.Locks || h.Maintenance() != d.Maintenance || h.OutcomeModel() != d.Model {
		t.Fatal("accessors must return the wired services")
	}
	h.Emit(ctx, "schedules_changed", map[string]any{"id": "s1"})
	h.PushNotice(ctx, schedules.Transition{ScheduleID: "s1", OccurrenceID: "o1", Outcome: "success"})
	h.PushBotUnavailable(ctx, schedules.Schedule{ID: "s1", Name: "n", ProjectID: "p1", CodeNo: 3}, "o1", "bot_stopped")
	if run, err := h.RestartIdle(ctx, "b1"); run != "r9" || err != nil {
		t.Fatalf("restart %q %v", run, err)
	}
	h.AnnounceRevoked(ctx, "t1", lcq.Revoked{BotID: "b1"})
	h.PublishPrompt(ctx, "b1", "m1")
	h.EmitTurn(ctx, "t2")
	h.Kick("b1")
	h.ScheduleFlush("b1")
	want := []string{
		"emit schedules_changed map[id:s1]",
		"push s1 o1 success",
		"push-unavailable " + (&schedules.Schedule{CodeNo: 3}).Code() + " n bot_stopped p1 s1 o1",
		fmt.Sprintf("restart b1 %+v", ports.StartOpts{RequireIdle: true, RequireNoQueued: true}),
		"revoked t1 b1",
		"prompt b1 m1",
		"turn t2",
		"kick b1",
		"flush b1",
	}
	got := rec.Calls()
	if len(got) != len(want) {
		t.Fatalf("calls:\n%s", strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
	text, empty := h.PaneText("claude", "hello")
	if text == "" || empty {
		t.Fatalf("pane text %q %v", text, empty)
	}
}

func TestDispatchKickAndSpawnRunOnTheDaemonLifetimeNotTheCallersContext(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	defer stop()
	d, rec := schedulestest.Deps(life)
	h, _ := schedules.NewLiveHost(d)
	caller, cancel := context.WithCancel(context.Background())
	cancel()
	h.Dispatch(caller, "o1")
	h.Kick("b1")
	h.Spawn("clear-after-done", func(context.Context) {})
	rec.Wait.Wait()
	for _, ctx := range rec.SpawnContexts() {
		if ctx != life {
			t.Fatal("background work must be tied to the daemon lifetime")
		}
	}
	if !slices.Contains(rec.Calls(), "dispatch o1 live=true") {
		t.Fatalf("dispatch must outlive the canceled caller: %v", rec.Calls())
	}
	if !slices.Contains(rec.Calls(), "spawn schedules-base-dispatch") || !slices.Contains(rec.Calls(), "spawn clear-after-done") {
		t.Fatalf("calls: %v", rec.Calls())
	}
}

type failingEmitter struct{}

func (failingEmitter) Emit(context.Context, string, any) error { return errors.New("bus closed") }

func TestEmitFailureIsLoggedNotPropagated(t *testing.T) {
	d, _ := schedulestest.Deps(context.Background())
	d.Events = failingEmitter{}
	h, _ := schedules.NewLiveHost(d)
	h.Emit(context.Background(), "schedules_changed", map[string]any{})
}

func TestLiveHostEmitReachesTheEventBus(t *testing.T) {
	bus := eventbus.NewBus()
	d, _ := schedulestest.Deps(context.Background())
	d.Events = bus
	h, _ := schedules.NewLiveHost(d)
	before := bus.CurrentSeq()
	h.Emit(context.Background(), "schedules_changed", map[string]any{"project_id": "p1", "id": "s1"})
	evs, _ := bus.Backlog(before)
	if len(evs) != 1 || evs[0].Kind != "schedules_changed" {
		t.Fatalf("events: %+v", evs)
	}
}

func TestRunnerTicksThroughTheLiveHost(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	d, _ := schedulestest.Deps(context.Background())
	h, _ := schedules.NewLiveHost(d)
	if err := schedules.NewRunner(store, h).Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}
