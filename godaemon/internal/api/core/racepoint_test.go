package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

type dropped struct {
	ctx    context.Context
	cancel context.CancelFunc
	hooks  *racepoint.Hooks
	gate   *racepoint.Gate
	done   chan struct{}
}

func dropAt(point racepoint.Point, key string) *dropped {
	ctx, hooks := racepoint.With(context.Background())
	ctx, cancel := context.WithCancel(ctx)
	d := &dropped{ctx: ctx, cancel: cancel, hooks: hooks, gate: racepoint.NewGate(), done: make(chan struct{})}
	hooks.Arm(point, key, d.gate.Hold)
	hooks.Arm(pointDetachDone, key, func(context.Context) { close(d.done) })
	return d
}

func (d *dropped) run(t *testing.T, call func(ctx context.Context) error) {
	t.Helper()
	errc := make(chan error, 1)
	go func() { errc <- call(d.ctx) }()
	<-d.gate.Reached()
	d.cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("the dropped handler returns at once, got %v", err)
	}
	d.gate.Release()
	<-d.done
}

func TestABotDeleteWhoseHandlerIsDroppedAfterTheDecisionStillFinishes(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	d := dropAt(pointDeleteBotAfterDecided, "b1")
	d.run(t, func(ctx context.Context) error {
		_, err := e.callCtx(ctx, user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
		return err
	})
	if !e.deletedAt("k1") || !e.del.has("complete:i-b1") || !e.del.has("purge:b1") {
		t.Fatal(e.del.events)
	}
}

func TestAProjectDeleteWhoseHandlerIsDroppedAfterTheDecisionStillFinishes(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	d := dropAt(pointDeleteProjectAfterCommit, "p1")
	d.run(t, func(ctx context.Context) error {
		_, err := e.callCtx(ctx, user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
		return err
	})
	if !e.deletedAt("k1") || !e.del.has("complete:i-p1") {
		t.Fatal(e.del.events)
	}
}

func (e *coreEnv) adoptChild(id string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,parent_bot_id,created_at) VALUES (?,'p1',?,'claude','tok','child','b1',?)", id, id, db.Now())
}

func TestAChildAdoptedAfterTheSnapshotIsSoftDeletedWithTheProject(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(pointDeleteAfterIntent, "p1", func(context.Context) { e.adoptChild("late") })
	if _, err := e.callCtx(ctx, user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); err != nil {
		t.Fatal(err)
	}
	if !e.deletedAt("late") || hooks.Hits(pointDeleteAfterIntent, "p1") != 1 {
		t.Fatal("a child that showed up after the snapshot must not stay a live row")
	}
}

func TestAChildAdoptedBeforeTheLocksAreTakenJoinsTheSnapshot(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(pointDeleteProjectBeforeLock, "p1", func(context.Context) { e.adoptChild("early") })
	if _, err := e.callCtx(ctx, user, deleteProjectRoute, "DELETE", "/api/projects/p1", ""); err != nil {
		t.Fatal(err)
	}
	if !e.deletedAt("early") || hooks.Hits(pointDeleteProjectBeforeLock, "p1") != 2 {
		t.Fatalf("the relist after locking retries once: hits=%d", hooks.Hits(pointDeleteProjectBeforeLock, "p1"))
	}
	found := false
	for _, b := range e.del.payloads[0]["bots"].([]any) {
		found = found || b.(map[string]any)["id"] == "early"
	}
	if !found {
		t.Fatalf("it is in the durable intent snapshot: %v", e.del.payloads[0])
	}
}

func TestABotThatKeepsAdoptingChildrenGivesUpAfterThreeTries(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	ctx, hooks := racepoint.With(context.Background())
	var arm func(n int)
	arm = func(n int) {
		hooks.Arm(pointDeleteProjectBeforeLock, "p1", func(context.Context) {
			e.adoptChild("churn-" + string(rune('a'+n)))
			arm(n + 1)
		})
	}
	arm(0)
	_, err := e.callCtx(ctx, user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcConflict, "children_changed")
	if e.del.has("begin:delete_project:p1") {
		t.Fatal("nothing decided")
	}
}

type blockingBots struct {
	fakeBots
	point racepoint.Point
	seen  []error
}

func (b *blockingBots) StartBotWith(ctx context.Context, id string, o ports.StartOpts) (string, error) {
	racepoint.Hit(ctx, b.point, id)
	b.seen = append(b.seen, ctx.Err())
	return b.fakeBots.StartBotWith(ctx, id, o)
}

func (b *blockingBots) RestartBotWith(ctx context.Context, id string, o ports.StartOpts) (string, error) {
	racepoint.Hit(ctx, b.point, id)
	b.seen = append(b.seen, ctx.Err())
	return b.fakeBots.RestartBotWith(ctx, id, o)
}

func (b *blockingBots) StopBot(ctx context.Context, id string) (bool, error) {
	racepoint.Hit(ctx, b.point, id)
	b.seen = append(b.seen, ctx.Err())
	return true, nil
}

func TestLifecycleWorkWhoseHandlerIsDroppedStillFinishes(t *testing.T) {
	for _, c := range []struct {
		point racepoint.Point
		h     handlerFunc
	}{{"start_before_running", startBotRoute}, {"restart_after_stop", restartBotRoute}} {
		e := newCoreEnv(t)
		e.userBot("b1", "alfa")
		e.newRun("r-new", "b1", "")
		bots := &blockingBots{fakeBots: fakeBots{runID: "r-new"}, point: c.point}
		e.rt.Bots = bots
		d := dropAt(c.point, "b1")
		d.run(t, func(ctx context.Context) error {
			_, err := e.callCtx(ctx, user, c.h, "POST", "/api/bots/b1/x", "")
			return err
		})
		if len(bots.seen) != 1 || bots.seen[0] != nil {
			t.Fatalf("%s: the detached work must not see the client's cancellation: %v", c.point, bots.seen)
		}
		if c.point == "restart_after_stop" && (bots.forcedDone != 1 || *bots.finished[0] != "r-new" || e.emits.kinds()[0] != "bot_changed") {
			t.Fatalf("restart bookkeeping after the drop: forced=%d finished=%v emits=%v", bots.forcedDone, bots.finished, e.emits.kinds())
		}
	}
}

func TestRacePointNamesMatchRust(t *testing.T) {
	api, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []racepoint.Point{pointDeleteAfterIntent, pointDeleteBotAfterDecided, pointDeleteProjectBeforeLock, pointDeleteProjectAfterCommit} {
		if p == "" || !strings.Contains(string(api), `race_point::hit("`+string(p)+`"`) {
			t.Errorf("drifted from Rust: %q", p)
		}
	}
	if pointDetachDone != "detach_done" {
		t.Error(pointDetachDone)
	}
}

type ctxStopper struct {
	fakes
	seen []error
}

func (s *ctxStopper) StopBot(ctx context.Context, bot ports.BotID) (bool, error) {
	s.seen = append(s.seen, ctx.Err())
	return true, nil
}

func TestAStopWhoseClientIsGoneStillRunsUncancelled(t *testing.T) {
	s := &ctxStopper{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/api/bots/b1/stop", nil).WithContext(ctx)
	r.SetPathValue("id", "b1")
	w := httptest.NewRecorder()
	stopBot(w, r, &Runtime{Stop: s})
	if len(s.seen) != 1 || s.seen[0] != nil || w.Code != http.StatusOK {
		t.Fatalf("the stop must not see the client's cancellation: %v %d", s.seen, w.Code)
	}
}
