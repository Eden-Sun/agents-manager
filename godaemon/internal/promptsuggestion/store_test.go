package promptsuggestion

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	evrunner "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func ptr(s string) *string { return &s }

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

var rule = strings.Repeat("─", 40)

func suggestionScreen(text string) string {
	return rule + "\n\x1b[38;5;8m❯\x1b[0m \x1b[2m" + text + "\x1b[0m\n" + rule + "\n  host | pt\n"
}

func typedScreen(text string) string {
	return rule + "\n❯ " + text + "\n" + rule + "\n  host | pt\n"
}

type events struct {
	mu     sync.Mutex
	status []string
}

func (e *events) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = append(e.status, string(bot))
	return nil
}
func (e *events) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.status)
}

type reader struct {
	mu     sync.Mutex
	screen map[string]string
	reads  int
}

func (r *reader) set(pane, s string) {
	r.mu.Lock()
	r.screen[pane] = s
	r.mu.Unlock()
}

func (r *reader) ReadStyledRunPane(_ context.Context, _ ports.BotID, _ *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if source != ports.PaneReadVisible || lines != 80 {
		return nil, nil
	}
	s, ok := r.screen[pane]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (r *reader) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	s, _ := r.ReadStyledRunPane(ctx, "", nil, pane, ports.PaneReadSource(source), lines)
	if s == nil {
		return "", context.Canceled
	}
	return *s, nil
}

type inline struct{}

func (inline) PortMode() ports.Mode                                       { return ports.ModeReplay }
func (inline) Go(ctx context.Context, _ string, fn func(context.Context)) { fn(ctx) }
func (inline) Wait()                                                      {}

type clock struct {
	*portstest.FakeClock
	slept []time.Duration
	on    func(n int)
	cut   error
}

func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	if c.cut != nil {
		return c.cut
	}
	c.Advance(d)
	if c.on != nil {
		c.on(len(c.slept))
	}
	return nil
}

type fx struct {
	t      *testing.T
	store  *db.CoreStore
	o      *Observer
	ev     *events
	reader *reader
	clock  *clock
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','sugg','claude','h','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane-s','test','t');`

func newFx(t *testing.T) *fx {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	f := &fx{t: t, store: store, ev: &events{}, reader: &reader{screen: map[string]string{}}, clock: &clock{FakeClock: portstest.NewFakeClock(0)}}
	f.o = &Observer{Store: NewStore(), DB: store, Reader: f.reader, Events: f.ev, Clock: f.clock, Tasks: inline{}}
	return f
}

func (f *fx) exec(q string) {
	f.t.Helper()
	if err := f.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fx) run() db.Run {
	f.t.Helper()
	var r *db.Run
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](context.Background(), q, "r")
		return err
	}); err != nil || r == nil {
		f.t.Fatal(err)
	}
	return *r
}

func (f *fx) projected() any {
	r := f.run()
	return f.o.Store.PromptSuggestion(r.ID, &r.AgentStatus)
}

func TestTheStoreReportsChangesAndForgets(t *testing.T) {
	t.Parallel()
	s := NewStore()
	id := "run-" + db.NewULID()
	eq(t, s.Forget(id), false, "沒有東西可忘：沒變")
	eq(t, s.Set(id, ptr("甲")), true, "set")
	eq(t, s.Set(id, ptr("甲")), false, "同一句：沒變")
	eq(t, s.Set(id, ptr("乙")), true, "換句：變了")
	got, ok := s.Of(id)
	eq(t, ok && got == "乙", true, "of")
	eq(t, s.Forget(id), true, "forget")
	_, ok = s.Of(id)
	eq(t, ok, false, "forgotten")
	m := map[string]string{id: "丙", "other": "保留"}
	retainRunsIn(m, []string{"other"})
	_, ok = m[id]
	eq(t, ok, false, "run 結束（不在名單上）就清帳")
	eq(t, m["other"], "保留", "kept")
	s.Set("x", ptr("a"))
	s.Set("y", ptr("b"))
	s.RetainRuns([]string{"y"})
	_, ok = s.Of("x")
	eq(t, ok, false, "RetainRuns drops ended runs")
}

func TestTheProjectionOnlyCarriesItWhileIdle(t *testing.T) {
	t.Parallel()
	s := NewStore()
	id := "run-" + db.NewULID()
	s.Set(id, ptr("跑一次完整測試"))
	eq(t, s.PromptSuggestion(id, ptr("idle")), any("跑一次完整測試"), "idle")
	for _, status := range []*string{ptr("working"), ptr("blocked"), ptr("unknown"), nil} {
		eq(t, s.PromptSuggestion(id, status), nil, "不是閒著，不帶")
	}
	s.Forget(id)
	eq(t, s.PromptSuggestion(id, ptr("idle")), nil, "forgotten")
}

func TestObservingAStyledScreenPublishesTheSuggestionAndFollowsIt(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", suggestionScreen("跑一次完整測試"))
	eq(t, f.projected(), nil, "還沒讀過：欄位在、值是 null")
	has, ok := f.o.Observe(context.Background(), f.run())
	eq(t, has && ok, true, "observe")
	eq(t, f.projected(), any("跑一次完整測試"), "projected")
	eq(t, f.ev.count(), 1, "變了才推一次")
	has, ok = f.o.Observe(context.Background(), f.run())
	eq(t, has && ok, true, "again")
	eq(t, f.ev.count(), 1, "同一句不重推")
	f.reader.set("pane-s", suggestionScreen("再補一個測試"))
	has, ok = f.o.Observe(context.Background(), f.run())
	eq(t, has && ok, true, "changed")
	eq(t, f.projected(), any("再補一個測試"), "new sentence")
	f.reader.set("pane-s", typedScreen("我自己打的"))
	has, ok = f.o.Observe(context.Background(), f.run())
	eq(t, !has && ok, true, "typed text is not a suggestion")
	eq(t, f.projected(), nil, "cleared")
}

func TestItIsNullForOtherKindsAndBusyRuns(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", suggestionScreen("甲"))
	f.exec("UPDATE bots SET kind='codex' WHERE id='b'")
	has, ok := f.o.Observe(context.Background(), f.run())
	eq(t, !has && ok, true, "codex")
	_, set := f.o.Store.Of("r")
	eq(t, set, false, "codex never recorded")
	f.exec("UPDATE bots SET kind='claude' WHERE id='b'")
	f.reader.set("pane-s", suggestionScreen("乙"))
	has, ok = f.o.Observe(context.Background(), f.run())
	eq(t, has && ok, true, "claude idle")
	f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	has, ok = f.o.Observe(context.Background(), f.run())
	eq(t, !has && ok, true, "busy")
	_, set = f.o.Store.Of("r")
	eq(t, set, false, "離開 idle 就忘掉")
}

func TestAnUnreadablePaneChangesNothing(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.o.Store.Set("r", ptr("留著"))
	_, ok := f.o.Observe(context.Background(), f.run())
	eq(t, ok, false, "讀不到不等於建議消失")
	got, _ := f.o.Store.Of("r")
	eq(t, got, "留著", "kept")
	f.exec("UPDATE runs SET pane_id=' ' WHERE id='r'")
	_, ok = f.o.Observe(context.Background(), f.run())
	eq(t, ok, false, "no pane")
}

func TestOnIdleRereadsOnTheBurstScheduleUntilItSeesOne(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", typedScreen(""))
	f.clock.on = func(n int) {
		if n == 3 {
			f.reader.set("pane-s", suggestionScreen("補一句"))
		}
	}
	f.o.OnIdle(f.run())
	eq(t, len(f.clock.slept), 3, "看到建議就停")
	eq(t, f.clock.slept[0] == 1500*time.Millisecond && f.clock.slept[1] == 2000*time.Millisecond && f.clock.slept[2] == 3500*time.Millisecond, true, "burst offsets")
	got, _ := f.o.Store.Of("r")
	eq(t, got, "補一句", "recorded")

	g := newFx(t)
	g.reader.set("pane-s", typedScreen(""))
	g.clock.on = func(n int) {
		if n == 2 {
			g.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
		}
	}
	g.o.OnIdle(g.run())
	eq(t, len(g.clock.slept), 2, "不再 idle 就停")

	h := newFx(t)
	h.reader.set("pane-s", typedScreen(""))
	h.o.OnIdle(h.run())
	eq(t, len(h.clock.slept), 4, "最多 4 次")
}

func TestTheSweepReadsStyledOnlyWhenTheComposerHasText(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.o.Store.Set("r", ptr("舊的"))
	f.o.ObserveSweep(context.Background(), f.run(), typedScreen(""), f.reader, "pane-s")
	eq(t, f.reader.reads, 0, "空的輸入列不必多讀")
	_, set := f.o.Store.Of("r")
	eq(t, set, false, "空框：沒有建議")
	f.reader.set("pane-s", suggestionScreen("新的一句"))
	plain := typedScreen("新的一句")
	f.o.ObserveSweep(context.Background(), f.run(), plain, f.reader, "pane-s")
	got, _ := f.o.Store.Of("r")
	eq(t, got, "新的一句", "styled read finds the dim hint")
	f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	f.o.ObserveSweep(context.Background(), f.run(), plain, f.reader, "pane-s")
	_, set = f.o.Store.Of("r")
	eq(t, set, false, "busy forgets")
}

var _ evrunner.PromptSuggestions = (*Observer)(nil)
var _ interface {
	PromptSuggestion(runID string, status *string) any
} = (*Store)(nil)

func TestTheLastBurstWaitsUntilFourteenSeconds(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", typedScreen(""))
	f.o.OnIdle(f.run())
	eq(t, len(f.clock.slept), 4, "four reads")
	eq(t, f.clock.slept[3], 7000*time.Millisecond, "14s minus the 7s already waited")
}

func TestOnIdleStopsWhenTheRunIsGone(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", typedScreen(""))
	f.clock.on = func(n int) {
		if n == 1 {
			f.exec("DELETE FROM runs WHERE id='r'")
		}
	}
	f.o.OnIdle(f.run())
	eq(t, len(f.clock.slept), 1, "run gone: stop")
	eq(t, f.reader.reads, 0, "nothing read")
}

func TestLeavingIdleForgetsAndTellsTheWebOnlyIfSomethingWasForgotten(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	_, _ = f.o.Observe(context.Background(), f.run())
	eq(t, f.ev.count(), 0, "nothing to forget, nothing to push")
	f.o.Store.Set("r", ptr("甲"))
	has, ok := f.o.Observe(context.Background(), f.run())
	eq(t, !has && ok, true, "busy")
	eq(t, f.ev.count(), 1, "forgotten: pushed once")

	g := newFx(t)
	g.o.Store.Set("r", ptr("乙"))
	g.reader.set("pane-s", suggestionScreen("乙"))
	g.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	has, ok = g.o.Observe(context.Background(), g.run())
	eq(t, !has && ok, true, "stopped though idle")
	_, set := g.o.Store.Of("r")
	eq(t, set, false, "a stopped run forgets")
	eq(t, g.reader.reads, 0, "a stopped run is not read")
}

func TestNoPaneOrNoScreenIsNotASuggestion(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.exec("UPDATE runs SET pane_id=NULL WHERE id='r'")
	has, ok := f.o.Observe(context.Background(), f.run())
	eq(t, has || ok, false, "no pane")
	g := newFx(t)
	has, ok = g.o.Observe(context.Background(), g.run())
	eq(t, has || ok, false, "no screen")
}

func TestAnUnreadableStyledSweepChangesNothing(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.o.Store.Set("r", ptr("留著"))
	f.o.ObserveSweep(context.Background(), f.run(), typedScreen("留著"), f.reader, "pane-s")
	eq(t, f.reader.reads, 1, "styled read tried")
	got, set := f.o.Store.Of("r")
	eq(t, set && got == "留著", true, "讀不到不等於建議消失")
	eq(t, f.ev.count(), 0, "nothing pushed")
}

func TestOnIdleStopsWhenTheWaitIsCutOrTheRunStopsRunning(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.reader.set("pane-s", suggestionScreen("補一句"))
	f.clock.cut = context.Canceled
	f.o.OnIdle(f.run())
	eq(t, len(f.clock.slept), 1, "a cut wait ends the burst")
	eq(t, f.reader.reads, 0, "nothing is read after a cut wait")

	g := newFx(t)
	g.reader.set("pane-s", typedScreen(""))
	g.clock.on = func(n int) {
		if n == 2 {
			g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
		}
	}
	g.o.OnIdle(g.run())
	eq(t, len(g.clock.slept), 2, "a run that stopped running ends the burst though it still reads idle")
}

func TestTheObserverForgetsARunOnRequest(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.o.Store.Set("r", ptr("甲"))
	f.o.Forget("r")
	_, set := f.o.Store.Of("r")
	eq(t, set, false, "forgotten")
	eq(t, f.ev.count(), 0, "the caller pushes the status itself")
}

func TestABlankPaneIsNeverReadAndAStoppedRunIsForgottenByTheSweep(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.exec("UPDATE runs SET pane_id=' ' WHERE id='r'")
	f.reader.set(" ", suggestionScreen("甲"))
	has, ok := f.o.Observe(context.Background(), f.run())
	eq(t, has || ok, false, "a blank pane id is no pane")
	eq(t, f.reader.reads, 0, "a blank pane id is not read")

	g := newFx(t)
	g.o.Store.Set("r", ptr("乙"))
	g.reader.set("pane-s", suggestionScreen("乙"))
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	g.o.ObserveSweep(context.Background(), g.run(), typedScreen("乙"), g.reader, "pane-s")
	_, set := g.o.Store.Of("r")
	eq(t, set, false, "a run that is not running forgets though it reads idle")
	eq(t, g.reader.reads, 0, "and its pane is not read")
	eq(t, g.ev.count(), 1, "the web is told once")
}
