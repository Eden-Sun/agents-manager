package deferredlive

import (
	"context"
	"sync/atomic"
	"testing"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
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
		"apply":  func(d *Deps) { d.Apply = nil },
		"events": func(d *Deps) { d.Events = nil },
		"clock":  func(d *Deps) { d.Clock = nil },
		"tasks":  func(d *Deps) { d.Tasks = nil },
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
		if _, ok := s.takeForApply(bot); !ok {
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
	if _, ok := s.takeForApply("b"); !ok {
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
