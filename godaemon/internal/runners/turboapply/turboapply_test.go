package turboapply

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

type world struct {
	on        bool
	now       time.Time
	bots      map[string]db.Bot
	runs      map[string]db.Run
	excluded  map[string]bool
	offline   map[string]bool
	hosts     map[string]string
	fail      map[string]error
	leaveDown map[string]bool
	noEffort  map[string]bool
	restarts  []string
	starts    []string
	queued    []func()
	seq       int
}

func newWorld(bots ...string) *world {
	w := &world{now: time.Unix(1000, 0), bots: map[string]db.Bot{}, runs: map[string]db.Run{}, excluded: map[string]bool{},
		offline: map[string]bool{}, hosts: map[string]string{}, fail: map[string]error{}, leaveDown: map[string]bool{}, noEffort: map[string]bool{}}
	for _, id := range bots {
		w.bot(id, "idle")
	}
	return w
}

func (w *world) bot(id, status string) {
	model := "opus"
	w.bots[id] = db.Bot{ID: id, Kind: "claude", Model: &model}
	w.launch(id, status, false)
	w.hosts[id] = "local"
}

func (w *world) launch(id, status string, fable bool) {
	w.seq++
	rev := "abc"
	if fable {
		rev += LaunchMark
	}
	w.runs[id] = db.Run{ID: id + "-" + time.Unix(int64(w.seq), 0).Format("05"), BotID: id, State: "running", AgentStatus: status, PolicyRev: &rev}
}

func (w *world) setStatus(id, status string) {
	r := w.runs[id]
	r.AgentStatus = status
	w.runs[id] = r
}

func (w *world) applier(t *testing.T) *Applier {
	t.Helper()
	relaunch := func(e Entry) error {
		id := e.Bot.ID
		if err := w.fail[id]; err != nil {
			if w.leaveDown[id] {
				r := w.runs[id]
				r.State = "exited"
				w.runs[id] = r
			}
			return err
		}
		w.launch(id, "idle", w.on && !w.excluded[id])
		return nil
	}
	a, err := New(Deps{
		Enabled: func() (bool, error) { return w.on, nil },
		Decide: func(_ context.Context, bot db.Bot) (turbo.Decision, error) {
			if !w.on {
				return turbo.Decision{Reason: "off"}, nil
			}
			if w.excluded[bot.ID] {
				return turbo.Decision{Reason: "child"}, nil
			}
			if bot.Model != nil && IsTurboModel(*bot.Model) {
				return turbo.Decision{Reason: turbo.ReasonAlready}, nil
			}
			return turbo.Decision{Applies: true, Model: turbo.Model}, nil
		},
		Launch: func(_ context.Context, bot db.Bot) (turbo.Decision, error) {
			if w.on && w.noEffort[bot.ID] {
				return turbo.Decision{Reason: turbo.ReasonEffort}, nil
			}
			return turbo.Decision{}, nil
		},
		Running: func(context.Context) ([]Entry, error) {
			var out []Entry
			for id, r := range w.runs {
				if r.State == "running" {
					out = append(out, Entry{Bot: w.bots[id], Host: w.hosts[id], Run: r})
				}
			}
			return out, nil
		},
		Latest: func(_ context.Context, id string) (*db.Run, error) {
			r := w.runs[id]
			return &r, nil
		},
		HostOnline: func(_ context.Context, e Entry) bool { return !w.offline[e.Host] },
		Restart: func(_ context.Context, e Entry) error {
			w.restarts = append(w.restarts, e.Bot.ID)
			return relaunch(e)
		},
		Start: func(_ context.Context, e Entry) error {
			w.starts = append(w.starts, e.Bot.ID)
			return relaunch(e)
		},
		Changed: func(context.Context) {},
		Go: func(ctx context.Context, _ string, fn func(context.Context)) {
			w.queued = append(w.queued, func() { fn(ctx) })
		},
		Now: func() time.Time { return w.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *world) drain() {
	for len(w.queued) > 0 {
		fn := w.queued[0]
		w.queued = w.queued[1:]
		fn()
	}
}

func (w *world) pass(a *Applier) {
	a.Pass(context.Background())
	w.drain()
}

func (w *world) toggle(a *Applier, on bool) {
	w.on = on
	a.Changed()
	w.drain()
	w.now = w.now.Add(Debounce)
}

func counts(t *testing.T, a *Applier) turbo.Counts {
	t.Helper()
	c, err := a.Counts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func want(t *testing.T, got []string, ids ...string) {
	t.Helper()
	if !slices.Equal(got, ids) {
		t.Fatalf("got %v, want %v", got, ids)
	}
}

func TestADeployWithTheModeOffRestartsNothing(t *testing.T) {
	w := newWorld("a", "b")
	rev := "stale-for-some-other-reason"
	r := w.runs["a"]
	r.PolicyRev = &rev
	w.runs["a"] = r
	r = w.runs["b"]
	r.PolicyRev = nil
	w.runs["b"] = r
	a := w.applier(t)
	w.pass(a)
	want(t, w.restarts)
	if c := counts(t, a); c != (turbo.Counts{}) {
		t.Fatal(c)
	}
	if _, s := a.View(context.Background(), w.bots["a"], &r); s != nil {
		t.Fatal(s)
	}
}

func TestOnAndOffRestartEachIdleBotOnceAndLeaveItsModelAlone(t *testing.T) {
	w := newWorld("a", "kid")
	w.excluded["kid"] = true
	a := w.applier(t)
	w.toggle(a, true)
	if c := counts(t, a); c != (turbo.Counts{Waiting: 1, Excluded: 1}) {
		t.Fatal(c)
	}
	w.pass(a)
	w.pass(a)
	want(t, w.restarts, "a")
	if c := counts(t, a); c != (turbo.Counts{Switched: 1, Excluded: 1}) {
		t.Fatal(c)
	}
	w.toggle(a, false)
	if c := counts(t, a); c != (turbo.Counts{Waiting: 1}) {
		t.Fatal(c)
	}
	w.pass(a)
	w.pass(a)
	want(t, w.restarts, "a", "a")
	if c := counts(t, a); c != (turbo.Counts{}) {
		t.Fatal(c)
	}
	if *w.bots["a"].Model != "opus" {
		t.Fatal(*w.bots["a"].Model)
	}
}

func TestBusyBotsWaitForTheTurnToEnd(t *testing.T) {
	w := newWorld()
	w.bot("working", "working")
	w.bot("blocked", "blocked")
	a := w.applier(t)
	w.toggle(a, true)
	w.pass(a)
	want(t, w.restarts)
	w.setStatus("working", "idle")
	w.pass(a)
	want(t, w.restarts, "working")
}

func TestADraftOrBackgroundJobRefusalIsRetriedWithoutBackoff(t *testing.T) {
	for _, busy := range []string{"composer_draft", "background_jobs:1"} {
		w := newWorld("a")
		a := w.applier(t)
		w.toggle(a, true)
		w.fail["a"] = ports.NewLcConflict("not_idle", map[string]any{"busy": busy, "reason": "not_idle"})
		w.pass(a)
		delete(w.fail, "a")
		w.pass(a)
		want(t, w.restarts, "a", "a")
	}
}

func TestAQuickDoubleToggleRestartsNothing(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.on = true
	a.Changed()
	w.drain()
	w.now = w.now.Add(Debounce - time.Second)
	w.pass(a)
	w.on = false
	a.Changed()
	w.drain()
	w.now = w.now.Add(Debounce)
	w.pass(a)
	want(t, w.restarts)
}

func TestANewDaemonFinishesWhatTheOldOneStarted(t *testing.T) {
	w := newWorld("a", "b")
	w.on = true
	w.launch("a", "idle", true)
	w.pass(w.applier(t))
	want(t, w.restarts, "b")
}

func TestAnOfflineHostIsDoneWhenItComesBack(t *testing.T) {
	w := newWorld("a")
	w.hosts["a"] = "mac"
	w.offline["mac"] = true
	a := w.applier(t)
	w.toggle(a, true)
	w.pass(a)
	want(t, w.restarts)
	if c := counts(t, a); c != (turbo.Counts{Waiting: 1}) {
		t.Fatal(c)
	}
	w.offline["mac"] = false
	w.pass(a)
	want(t, w.restarts, "a")
}

func TestAtMostTwoRestartsRunAtOncePerHost(t *testing.T) {
	w := newWorld("a", "b", "c", "d")
	w.hosts["d"] = "mac"
	a := w.applier(t)
	w.toggle(a, true)
	a.Pass(context.Background())
	a.Pass(context.Background())
	if len(w.queued) != 3 {
		t.Fatal(len(w.queued))
	}
	w.drain()
	want(t, w.restarts, "a", "b", "d")
	w.pass(a)
	want(t, w.restarts, "a", "b", "d", "c")
}

func TestAFailedRestartBacksOff(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.toggle(a, true)
	w.fail["a"] = errors.New("boom")
	w.pass(a)
	w.pass(a)
	want(t, w.restarts, "a")
	w.now = w.now.Add(FirstBackoff)
	w.pass(a)
	want(t, w.restarts, "a", "a")
	w.now = w.now.Add(FirstBackoff)
	w.pass(a)
	want(t, w.restarts, "a", "a")
	w.now = w.now.Add(FirstBackoff)
	w.pass(a)
	want(t, w.restarts, "a", "a", "a")
}

func TestABotLeftDownByAFailedRestartIsStartedAgain(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.toggle(a, true)
	w.fail["a"], w.leaveDown["a"] = errors.New("boom"), true
	w.pass(a)
	w.pass(a)
	want(t, w.starts)
	delete(w.fail, "a")
	w.now = w.now.Add(FirstBackoff)
	w.pass(a)
	want(t, w.starts, "a")
	w.pass(a)
	want(t, w.starts, "a")
}

func TestABotTheUserStoppedIsNotStarted(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.toggle(a, true)
	w.fail["a"], w.leaveDown["a"] = errors.New("boom"), true
	w.pass(a)
	r := w.runs["a"]
	r.State = "stopped"
	w.runs["a"] = r
	w.now = w.now.Add(MaxBackoff)
	w.pass(a)
	want(t, w.starts)
}

func TestARestartThatChangesNothingIsGivenUp(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.toggle(a, true)
	a.d.Restart = func(_ context.Context, e Entry) error {
		w.restarts = append(w.restarts, e.Bot.ID)
		return nil
	}
	for range 10 {
		w.pass(a)
		w.now = w.now.Add(MaxBackoff)
	}
	want(t, w.restarts, "a", "a", "a")
}

func TestABotTheModeLeavesAloneIsNotRestarted(t *testing.T) {
	w := newWorld("a")
	w.excluded["a"] = true
	a := w.applier(t)
	w.toggle(a, true)
	w.pass(a)
	want(t, w.restarts)
	if c := counts(t, a); c != (turbo.Counts{Excluded: 1}) {
		t.Fatal(c)
	}
}

func TestTheViewNamesTheNextModelAndTheRunState(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.on = true
	run := w.runs["a"]
	if m, s := a.View(context.Background(), w.bots["a"], &run); m != turbo.Model || s != StateWaiting {
		t.Fatal(m, s)
	}
	if m, s := a.View(context.Background(), w.bots["a"], nil); m != turbo.Model || s != nil {
		t.Fatal(m, s)
	}
	w.on = false
	if m, s := a.View(context.Background(), w.bots["a"], &run); m != "opus" || s != nil {
		t.Fatal(m, s)
	}
}

func TestABotOnItsOwnFableIsSwitchedAndNeverRestarted(t *testing.T) {
	w := newWorld("a", "b")
	for _, id := range []string{"a", "b"} {
		model := "claude-fable-5-2"
		if id == "a" {
			model = turbo.Model
		}
		bot := w.bots[id]
		bot.Model = &model
		w.bots[id] = bot
	}
	w.launch("b", "idle", true)
	a := w.applier(t)
	w.toggle(a, true)
	w.pass(a)
	w.toggle(a, false)
	w.pass(a)
	want(t, w.restarts)
	w.on = true
	delete(w.bots, "b")
	delete(w.runs, "b")
	if c := counts(t, a); c != (turbo.Counts{Switched: 1}) {
		t.Fatal(c)
	}
}

func TestAnUnresolvedEffortWaitsWithBackoffWithoutRestarting(t *testing.T) {
	w := newWorld("a")
	w.noEffort["a"] = true
	a := w.applier(t)
	w.toggle(a, true)
	for range 10 {
		w.pass(a)
		w.now = w.now.Add(MaxBackoff)
	}
	want(t, w.restarts)
	if c := counts(t, a); c != (turbo.Counts{Waiting: 1}) {
		t.Fatal(c)
	}
	delete(w.noEffort, "a")
	w.pass(a)
	want(t, w.restarts, "a")
}

func TestARunWithoutARevisionIsJudgedByTheModelItRuns(t *testing.T) {
	w := newWorld("fable", "opus")
	for id, model := range map[string]string{"fable": "claude-fable-5-2", "opus": "claude-opus-5-6"} {
		r := w.runs[id]
		r.PolicyRev, r.RuntimeModel = nil, &model
		w.runs[id] = r
	}
	a := w.applier(t)
	w.pass(a)
	want(t, w.restarts)
	w.toggle(a, true)
	w.pass(a)
	want(t, w.restarts, "opus")
}

func TestARestartThatLeavesNoRevisionIsNotRepeatedForever(t *testing.T) {
	w := newWorld("a")
	a := w.applier(t)
	w.toggle(a, true)
	a.d.Restart = func(_ context.Context, e Entry) error {
		w.restarts = append(w.restarts, e.Bot.ID)
		r := w.runs[e.Bot.ID]
		r.PolicyRev = nil
		w.runs[e.Bot.ID] = r
		return nil
	}
	for range 10 {
		w.pass(a)
		w.now = w.now.Add(MaxBackoff)
	}
	want(t, w.restarts, "a", "a", "a")
}

func TestABotOnItsOwnFableIsNeverPending(t *testing.T) {
	for _, c := range []struct {
		name         string
		on, launched bool
		state        any
		counts       turbo.Counts
	}{
		{name: "on, launched by turbo then saved as fable", on: true, launched: true, state: StateSwitched, counts: turbo.Counts{Switched: 1}},
		{name: "on, launched on its own", on: true, state: StateSwitched, counts: turbo.Counts{Switched: 1}},
		{name: "off, launched by turbo", launched: true},
		{name: "off, launched on its own"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld("a")
			model := "claude-fable-5-2"
			bot := w.bots["a"]
			bot.Model = &model
			w.bots["a"] = bot
			w.launch("a", "idle", c.launched)
			w.on = c.on
			a := w.applier(t)
			w.pass(a)
			want(t, w.restarts)
			run := w.runs["a"]
			if m, s := a.View(context.Background(), bot, &run); m != model || s != c.state {
				t.Fatal(m, s)
			}
			if got := counts(t, a); got != c.counts {
				t.Fatal(got)
			}
		})
	}
}
