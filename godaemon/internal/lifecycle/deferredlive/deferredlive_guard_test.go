package deferredlive

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type countingTasks struct {
	ports.BgTasks
	n atomic.Int32
}

func (c *countingTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	c.n.Add(1)
	c.BgTasks.Go(ctx, name, fn)
}

func TestNewRefusesEachMissingDep(t *testing.T) {
	t.Parallel()
	f := &fakes{}
	full := Deps{Apply: f, Events: f, Clock: apibotcore.NewLiveClock(), Tasks: &portstest.FakeBgTasks{}}
	for name, cut := range map[string]func(*Deps){
		"apply":            func(d *Deps) { d.Apply = nil },
		"events":           func(d *Deps) { d.Events = nil },
		"clock":            func(d *Deps) { d.Clock = nil },
		"tasks":            func(d *Deps) { d.Tasks = nil },
		"typed nil apply":  func(d *Deps) { d.Apply = (*fakes)(nil) },
		"typed nil events": func(d *Deps) { d.Events = (*fakes)(nil) },
		"typed nil tasks":  func(d *Deps) { d.Tasks = (*portstest.FakeBgTasks)(nil) },
	} {
		d := full
		cut(&d)
		if _, err := New(d); err != ErrMissingDeps {
			t.Fatalf("missing %s must be refused, got %v", name, err)
		}
	}
}

func TestRetainBotsAlsoDropsAnInFlightApplyOfADeletedBot(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	for _, bot := range []string{"gone", "kept"} {
		s.Defer(bot, []string{"model"}, "r0", "r1", true)
		if _, _, ok := s.takeForApply(bot); !ok {
			t.Fatal(bot)
		}
	}
	s.RetainBots([]string{"kept"})
	if _, held := s.applying["gone"]; held {
		t.Fatal("a deleted bot's in-flight apply must be forgotten")
	}
	if _, held := s.applying["kept"]; !held {
		t.Fatal("a live bot's in-flight apply must stay")
	}
}

func TestApplyOnceRefusesWhileAnotherApplyIsInFlight(t *testing.T) {
	t.Parallel()
	s, f, _ := newService(t)
	s.Defer("b", []string{"fast"}, "base", "t1", false)
	if _, _, ok := s.takeForApply("b"); !ok {
		t.Fatal("first take")
	}
	s.Defer("b", []string{"effort"}, "t1", "t2", false)
	if _, ok := s.ApplyOnce(context.Background(), "b"); ok || f.applied() != 0 {
		t.Fatalf("a second apply must wait for the first: applied=%d", f.applied())
	}
	if !s.IsDeferred("b") {
		t.Fatal("the newer patch stays queued")
	}
}

func TestScheduleStartsNoTaskWithoutADeferredApply(t *testing.T) {
	t.Parallel()
	f := &fakes{}
	tasks := &countingTasks{BgTasks: &portstest.FakeBgTasks{}}
	s, err := New(Deps{Apply: f, Events: f, Clock: apibotcore.NewLiveClock(), Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	s.Schedule(context.Background(), "b")
	if n := tasks.n.Load(); n != 0 {
		t.Fatalf("an idle edge with nothing deferred must not start a task: %d", n)
	}
}

func TestABusyResultForABotDeletedDuringTheApplyIsDropped(t *testing.T) {
	t.Parallel()
	s, f, tasks := newService(t)
	s.Defer("gone", []string{"model"}, "r0", "r1", false)
	f.outcomes = []prompt.LiveApplyOutcome{{Kind: prompt.LiveFailed, Reason: "slash_gate: agent_busy"}}
	f.during = func() { s.RetainBots(nil) }
	if _, ok := s.ApplyOnce(context.Background(), "gone"); !ok {
		t.Fatal("the apply ran")
	}
	tasks.Wait()
	if s.IsDeferred("gone") {
		t.Fatal("a deleted bot's busy apply must not come back")
	}
	if _, held := s.applying["gone"]; held {
		t.Fatal("nothing may stay in flight for a deleted bot")
	}
}

func TestAStaleCompletionLeavesTheNewerApplyAlone(t *testing.T) {
	t.Parallel()
	s, _, _ := newService(t)
	s.Defer("b", []string{"model"}, "r0", "r1", false)
	old, oldGen, _ := s.takeForApply("b")
	s.RetainBots(nil)
	s.Defer("b", []string{"effort"}, "r1", "r2", false)
	_, newGen, ok := s.takeForApply("b")
	if !ok || newGen == oldGen {
		t.Fatalf("a new apply must get its own generation: %d %d", oldGen, newGen)
	}
	s.requeue("b", oldGen, old)
	if s.IsDeferred("b") {
		t.Fatal("a stale busy result must not requeue over the newer apply")
	}
	s.finish("b", oldGen)
	if cur, held := s.applying["b"]; !held || cur.gen != newGen {
		t.Fatalf("a stale completion must not clear the newer apply: %+v %v", cur, held)
	}
	s.finish("b", newGen)
	if _, held := s.applying["b"]; held {
		t.Fatal("the current completion clears it")
	}
}

type logRec struct {
	level slog.Level
	msg   string
}

type capture struct {
	mu   sync.Mutex
	bot  string
	recs []logRec
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }
func (c *capture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *capture) WithGroup(string) slog.Handler            { return c }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	mine := false
	r.Attrs(func(a slog.Attr) bool {
		mine = mine || (a.Key == "bot" && a.Value.String() == c.bot)
		return true
	})
	if mine {
		c.mu.Lock()
		c.recs = append(c.recs, logRec{r.Level, r.Message})
		c.mu.Unlock()
	}
	return nil
}

func (c *capture) take() []logRec {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.recs
	c.recs = nil
	return out
}

type failingEvents struct{ *fakes }

func (failingEvents) Emit(context.Context, string, any) error { return errors.New("bus closed") }

func TestEachOutcomeIsLoggedAtItsOwnLevel(t *testing.T) {
	logs := &capture{bot: "log-bot"}
	prev := slog.Default()
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s, f, _ := newService(t)
	for _, tc := range []struct {
		out  prompt.LiveApplyOutcome
		want []logRec
	}{
		{prompt.LiveApplyOutcome{Kind: prompt.LiveBookkeepingPending, Reason: "x"}, []logRec{{slog.LevelWarn, "deferred live apply is waiting for DB-only bookkeeping"}}},
		{prompt.LiveApplyOutcome{Kind: prompt.LiveFailed, Reason: "codex: readback_fast_mismatch"}, []logRec{{slog.LevelInfo, "deferred live apply failed; the restart badge stays"}}},
		{prompt.LiveApplyOutcome{Kind: prompt.LiveApplied}, nil},
	} {
		s.Defer("log-bot", []string{"fast"}, "base", "t", false)
		f.outcomes = []prompt.LiveApplyOutcome{tc.out}
		s.ApplyOnce(context.Background(), "log-bot")
		if got := logs.take(); !slices.Equal(got, tc.want) {
			t.Fatalf("%v: logs %+v, want %+v", tc.out.Kind, got, tc.want)
		}
	}
	broken, err := New(Deps{Apply: f, Events: failingEvents{f}, Clock: apibotcore.NewLiveClock(), Tasks: &portstest.FakeBgTasks{}})
	if err != nil {
		t.Fatal(err)
	}
	broken.Defer("log-bot", []string{"fast"}, "base", "t", false)
	broken.ApplyOnce(context.Background(), "log-bot")
	if got := logs.take(); !slices.Equal(got, []logRec{{slog.LevelWarn, "could not emit bot_changed"}}) {
		t.Fatalf("a failed emit must be warned once: %+v", got)
	}
}

func TestAnApplyThatPanicsDoesNotBlockTheNextApply(t *testing.T) {
	t.Parallel()
	s, f, _ := newService(t)
	s.Defer("b", []string{"model"}, "r0", "r1", false)
	f.during = func() { panic("apply blew up") }
	func() {
		defer func() { _ = recover() }()
		s.ApplyOnce(context.Background(), "b")
	}()
	if _, held := s.applying["b"]; held {
		t.Fatal("a panicked apply must not stay in flight")
	}
	s.Defer("b", []string{"effort"}, "r1", "r2", false)
	if _, ok := s.ApplyOnce(context.Background(), "b"); !ok || f.applied() != 2 {
		t.Fatalf("the next apply must run after a panic: applied=%d", f.applied())
	}
}
