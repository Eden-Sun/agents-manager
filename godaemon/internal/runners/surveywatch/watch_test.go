package surveywatch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type rec struct {
	calls      []string
	runs       []db.Run
	runsErr    error
	menu       func(r *db.Run) (bool, error)
	lockBusy   bool
	locked     bool
	accept     bool
	acceptErr  error
	rmOpen     map[string]bool
	pauseForce map[string]bool
	forgotten  [][]db.Run
}

func (r *rec) add(name string, run db.Run) { r.calls = append(r.calls, name+":"+run.ID) }

func (r *rec) ports() Ports {
	return Ports{
		ActiveRuns: func(context.Context) ([]db.Run, error) {
			return append([]db.Run(nil), r.runs...), r.runsErr
		},
		ObserveClaudeMenu: func(_ context.Context, run *db.Run, _ []string) (bool, error) {
			if run == nil {
				r.calls = append(r.calls, "menu:*")
				return false, nil
			}
			r.add("menu", *run)
			if r.menu != nil {
				return r.menu(run)
			}
			return true, nil
		},
		ForgetPaused: func(_ context.Context, runs []db.Run) { r.forgotten = append(r.forgotten, runs) },
		ForgetDangerousRm: func(_ context.Context, runs []db.Run) {
			r.forgotten = append(r.forgotten, runs)
		},
		ReblockIfPrompt:    func(_ context.Context, run db.Run) (bool, error) { r.add("reblock", run); return false, nil },
		SettleStaleWorking: func(_ context.Context, run db.Run) (bool, error) { r.add("stale", run); return false, nil },
		TryBotLock: func(string) (func(), bool) {
			if r.lockBusy {
				return nil, false
			}
			r.locked = true
			return func() { r.locked = false; r.calls = append(r.calls, "unlock") }, true
		},
		AcceptResumeMenu: func(_ context.Context, run db.Run) (bool, error) {
			r.add("resume", run)
			return r.accept, r.acceptErr
		},
		BotStatusChanged: func(_ context.Context, bot string) {
			r.calls = append(r.calls, fmt.Sprintf("status:%s:locked=%v", bot, r.locked))
		},
		ScheduleFlushQueued: func(bot string) { r.calls = append(r.calls, fmt.Sprintf("flush:%s:locked=%v", bot, r.locked)) },
		DangerousRmOpen:     func(id string) bool { return r.rmOpen[id] },
		DismissSurvey:       func(_ context.Context, run db.Run) { r.add("dismiss", run) },
		ObserveLimitMenu:    func(_ context.Context, run db.Run) { r.add("limit", run) },
		ObserveDangerousRm:  func(_ context.Context, run db.Run) { r.add("rm", run) },
		SessionPausedForced: func(id string) bool { return r.pauseForce[id] },
		ObserveSessionPause: func(_ context.Context, run db.Run) { r.add("paused", run) },
		ObserveCodexMigrate: func(_ context.Context, run db.Run) { r.add("migrate", run) },
		ObserveBlocked:      func(_ context.Context, run db.Run) { r.add("blocked", run) },
		ObserveCodexAsk:     func(_ context.Context, run db.Run) { r.add("ask", run) },
		SettleFalseBlocked:  func(_ context.Context, run db.Run) (bool, error) { r.add("false", run); return false, nil },
	}
}

func watcher(t *testing.T, r *rec) *Watcher {
	t.Helper()
	w, err := New(r.ports())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestNewRefusesAMissingPort(t *testing.T) {
	p := (&rec{}).ports()
	p.ObserveCodexAsk = nil
	if _, err := New(p); err == nil || !strings.Contains(err.Error(), "ObserveCodexAsk") {
		t.Fatalf("err = %v", err)
	}
}

func TestMenuSlotsAreSingleFlightAndBounded(t *testing.T) {
	m := NewMenuSchedule()
	c := &clock{t: time.Unix(1000, 0)}
	m.now = c.now
	s := m.acquire("run")
	if !s.mu.TryLock() {
		t.Fatal("fresh slot locked")
	}
	s.last, s.valid = c.t, true
	again := m.acquire("run")
	if again != s || again.mu.TryLock() {
		t.Fatal("a held slot was handed out unlocked")
	}
	m.release("run", again, false)
	s.mu.Unlock()
	m.release("run", s, false)
	got := m.acquire("run")
	if got != s || !got.valid || c.t.Sub(got.last) >= MenuSweep {
		t.Fatal("recent slot forgotten")
	}
	m.release("run", got, false)
	for i := 1; i < MenuMaxKeys; i++ {
		k := fmt.Sprintf("run-%d", i)
		sl := m.acquire(k)
		sl.last, sl.valid = c.t, true
		m.release(k, sl, false)
	}
	if m.acquire("overflow") != nil {
		t.Fatal("schedule grew past its bound")
	}
	c.t = c.t.Add(MenuSweep)
	if m.acquire("overflow") == nil {
		t.Fatal("stale slots were not reclaimed")
	}
}

func TestReclaimKeepsSlotsInUseOrLocked(t *testing.T) {
	m := NewMenuSchedule()
	c := &clock{t: time.Unix(1000, 0)}
	m.now = c.now
	inUse := m.acquire("in-use")
	locked := m.acquire("locked")
	locked.mu.Lock()
	m.release("locked", locked, false)
	idle := m.acquire("idle")
	m.release("idle", idle, false)
	m.acquire("trigger")
	if _, ok := m.keys["idle"]; ok {
		t.Fatal("unused, never-read slot survived reclaim")
	}
	if m.keys["in-use"] != inUse || m.keys["locked"] != locked {
		t.Fatal("reclaim dropped a slot that was held or locked")
	}
}

func runsOf(n int, status string) []db.Run {
	var out []db.Run
	for i := 0; i < n; i++ {
		out = append(out, db.Run{ID: fmt.Sprintf("r%02d", i), BotID: "b", AgentStatus: status})
	}
	return out
}

func menuRuns(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "menu:r") {
			out = append(out, strings.TrimPrefix(c, "menu:"))
		}
	}
	return out
}

func TestMenuTickReadsAtMostEightAndResumesAfterTheCursor(t *testing.T) {
	r := &rec{runs: runsOf(20, "idle")}
	r.runs[0], r.runs[19] = r.runs[19], r.runs[0]
	w := watcher(t, r)
	c := &clock{t: time.Unix(1000, 0)}
	w.menu.now = c.now
	w.MenuTick(context.Background())
	if r.calls[0] != "menu:*" {
		t.Fatalf("first call = %s", r.calls[0])
	}
	if got := menuRuns(r.calls); len(got) != MenuMaxReads || got[0] != "r00" || got[7] != "r07" {
		t.Fatalf("first tick = %v", got)
	}
	r.calls = nil
	w.MenuTick(context.Background())
	if got := menuRuns(r.calls); len(got) != MenuMaxReads || got[0] != "r08" {
		t.Fatalf("second tick = %v", got)
	}
	r.calls = nil
	w.MenuTick(context.Background())
	if got := menuRuns(r.calls); !reflect.DeepEqual(got, []string{"r16", "r17", "r18", "r19"}) {
		t.Fatalf("third tick skipped recent runs wrongly: %v", got)
	}
	r.calls = nil
	c.t = c.t.Add(MenuSweep)
	w.MenuTick(context.Background())
	if got := menuRuns(r.calls); len(got) != MenuMaxReads || got[0] != "r16" || got[4] != "r00" {
		t.Fatalf("after a sweep interval = %v", got)
	}
}

func TestMenuTickSkipsBusyRunsAndDoesNotCountQuietReads(t *testing.T) {
	r := &rec{runs: append(runsOf(3, "working"), db.Run{ID: "s0", AgentStatus: "unknown"}, db.Run{ID: "s1", AgentStatus: "blocked"}, db.Run{ID: "s2", AgentStatus: "idle"})}
	r.menu = func(run *db.Run) (bool, error) {
		switch run.ID {
		case "s0":
			return false, nil
		case "s1":
			return false, errors.New("read failed")
		}
		return true, nil
	}
	w := watcher(t, r)
	w.menu.now = (&clock{t: time.Unix(1000, 0)}).now
	w.MenuTick(context.Background())
	if got := r.calls; !reflect.DeepEqual(got, []string{"menu:*", "menu:s0", "menu:s1", "menu:s2"}) {
		t.Fatalf("calls = %v", got)
	}
	if _, ok := w.menu.keys["s0"]; ok {
		t.Fatal("a quiet read kept its slot")
	}
	if _, ok := w.menu.keys["s1"]; !ok {
		t.Fatal("a failed read dropped its slot")
	}
}

func TestMenuTickCursorStopsAtTheLastRunItWalkedEvenWhenSkipped(t *testing.T) {
	r := &rec{runs: []db.Run{{ID: "a", AgentStatus: "idle"}, {ID: "b", AgentStatus: "idle"}, {ID: "z", AgentStatus: "working"}}}
	w := watcher(t, r)
	c := &clock{t: time.Unix(1000, 0)}
	w.menu.now = c.now
	w.MenuTick(context.Background())
	r.runs = append(r.runs, db.Run{ID: "c", AgentStatus: "idle"})
	r.calls = nil
	c.t = c.t.Add(MenuSweep)
	w.MenuTick(context.Background())
	if got := r.calls; !reflect.DeepEqual(got, []string{"menu:*", "menu:a", "menu:b", "menu:c"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestMenuTickCountsFailedReadsTowardTheLimit(t *testing.T) {
	r := &rec{runs: runsOf(12, "idle"), menu: func(*db.Run) (bool, error) { return false, errors.New("x") }}
	w := watcher(t, r)
	w.menu.now = (&clock{t: time.Unix(1000, 0)}).now
	w.MenuTick(context.Background())
	if got := menuRuns(r.calls); len(got) != MenuMaxReads {
		t.Fatalf("reads = %v", got)
	}
}

func TestMenuTickGivesUpWhenRunsCannotBeRead(t *testing.T) {
	r := &rec{runsErr: errors.New("db")}
	w := watcher(t, r)
	w.MenuTick(context.Background())
	if len(r.calls) != 0 {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestSurveyTickCallsObserversByStatus(t *testing.T) {
	cases := map[string][]string{
		"working": {"reblock:r", "stale:r", "migrate:r"},
		"idle":    {"reblock:r", "resume:r", "unlock", "limit:r", "dismiss:r", "rm:r", "paused:r", "migrate:r"},
		"unknown": {"reblock:r", "stale:r", "resume:r", "unlock", "limit:r", "migrate:r"},
		"blocked": {"resume:r", "unlock", "limit:r", "dismiss:r", "rm:r", "migrate:r", "blocked:r", "ask:r", "false:r"},
	}
	for status, want := range cases {
		r := &rec{runs: []db.Run{{ID: "r", BotID: "b", AgentStatus: status}}}
		watcher(t, r).SurveyTick(context.Background())
		if !reflect.DeepEqual(r.calls, want) {
			t.Errorf("%s: calls = %v, want %v", status, r.calls, want)
		}
	}
}

func TestOpenDangerousRmAndForcedPauseAreObservedInAnyStatus(t *testing.T) {
	r := &rec{runs: []db.Run{{ID: "r", BotID: "b", AgentStatus: "working"}}, rmOpen: map[string]bool{"r": true}, pauseForce: map[string]bool{"r": true}}
	watcher(t, r).SurveyTick(context.Background())
	want := []string{"reblock:r", "stale:r", "dismiss:r", "rm:r", "paused:r", "migrate:r"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestAnAcceptedResumeMenuNotifiesUnderTheLockAndEndsThatRun(t *testing.T) {
	r := &rec{runs: []db.Run{{ID: "r", BotID: "b", AgentStatus: "idle"}, {ID: "q", BotID: "c", AgentStatus: "working"}}, accept: true}
	watcher(t, r).SurveyTick(context.Background())
	want := []string{"reblock:r", "resume:r", "status:b:locked=true", "flush:b:locked=true", "unlock", "reblock:q", "stale:q", "migrate:q"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestABusyBotLockOrAFailedAcceptFallsThrough(t *testing.T) {
	r := &rec{runs: []db.Run{{ID: "r", BotID: "b", AgentStatus: "blocked"}}, lockBusy: true, accept: true}
	watcher(t, r).SurveyTick(context.Background())
	if want := []string{"limit:r", "dismiss:r", "rm:r", "migrate:r", "blocked:r", "ask:r", "false:r"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("busy lock calls = %v", r.calls)
	}
	r = &rec{runs: []db.Run{{ID: "r", BotID: "b", AgentStatus: "blocked"}}, accept: true, acceptErr: errors.New("x")}
	watcher(t, r).SurveyTick(context.Background())
	if want := []string{"resume:r", "unlock", "limit:r", "dismiss:r", "rm:r", "migrate:r", "blocked:r", "ask:r", "false:r"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("failed accept calls = %v", r.calls)
	}
}

func TestSurveyTickStillForgetsEndedRunsWhenRunsCannotBeRead(t *testing.T) {
	r := &rec{runsErr: errors.New("db")}
	watcher(t, r).SurveyTick(context.Background())
	if len(r.forgotten) != 2 || r.forgotten[0] != nil || r.forgotten[1] != nil || len(r.calls) != 0 {
		t.Fatalf("forgotten = %v calls = %v", r.forgotten, r.calls)
	}
}

func TestRunReturnsOnceTheContextIsCancelled(t *testing.T) {
	w := watcher(t, &rec{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}
