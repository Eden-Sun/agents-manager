package poller

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

var errBusy = errors.New("database is busy")

type fakes struct {
	mu sync.Mutex

	turnErr  func(call int) error
	turnOpen bool
	turnID   string
	runErr   func(call int) error
	botErr   func(call int) error
	status   string
	paneText string
	sent     []string
	sentErr  error

	turnCalls, runCalls, botCalls int

	emitted      []map[string]any
	clearErrs    []error
	clears       int
	finishes     int
	finishDone   bool
	fallbacks    int
	fallbackDone bool
	fallbackHeld []bool
	fallbackErr  error
	captured     int
	statusPushed int
	compaction   bool
	awaits       bool
	grokNotice   bool
	locks        ports.BotLock
	onFinish     func()
	panicLive    bool
	retry        classify.UpstreamRetry
	retrying     bool
	outages      []classify.UpstreamRetry
}

func (f *fakes) InFlightTurn(_ context.Context, run ports.RunID) (*db.Turn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turnCalls++
	if f.turnErr != nil {
		if err := f.turnErr(f.turnCalls); err != nil {
			return nil, err
		}
	}
	if !f.turnOpen {
		return nil, nil
	}
	return &db.Turn{ID: f.turnID, RunID: &run}, nil
}

func (f *fakes) Run(_ context.Context, run ports.RunID) (*db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runCalls++
	if f.runErr != nil {
		if err := f.runErr(f.runCalls); err != nil {
			return nil, err
		}
	}
	pane := "pane"
	return &db.Run{ID: run, BotID: "b", State: "running", AgentStatus: f.status, PaneID: &pane}, nil
}

func (f *fakes) Bot(_ context.Context, bot ports.BotID) (*db.Bot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.botCalls++
	if f.botErr != nil {
		if err := f.botErr(f.botCalls); err != nil {
			return nil, err
		}
	}
	return &db.Bot{ID: bot, Kind: "claude"}, nil
}

func (f *fakes) EchoTexts(context.Context, ports.TurnID) ([]string, error) { return f.sent, f.sentErr }

func (f *fakes) LiveReply(_, text string) string {
	f.mu.Lock()
	boom := f.panicLive
	f.mu.Unlock()
	if boom {
		panic("screen exploded")
	}
	return strings.TrimPrefix(text, "reply:")
}
func (f *fakes) LiveActivity(string, string) string { return "" }
func (f *fakes) LiveAlert(string, string) string    { return "" }
func (f *fakes) LiveRetry(string, string) (classify.UpstreamRetry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retry, f.retrying
}
func (f *fakes) UpstreamOutage(_ context.Context, _ db.Bot, _ ports.RunID, _ ports.TurnID, r classify.UpstreamRetry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outages = append(f.outages, r)
}
func (f *fakes) UpstreamOutageCleared(_ context.Context, _ db.Bot, _ ports.RunID, _ ports.TurnID) {}
func (f *fakes) StripEchoedPrompt(text, prompt string) string {
	return strings.TrimPrefix(text, prompt)
}
func (f *fakes) AwaitsInput(string, string) bool     { f.mu.Lock(); defer f.mu.Unlock(); return f.awaits }
func (f *fakes) NeedsStyledRead(string, string) bool { return false }
func (f *fakes) HasGrokLimitNotice(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.grokNotice
}
func (f *fakes) Begin(context.Context, db.Run, ports.TurnID) any { return nil }
func (f *fakes) Observe(context.Context, any, ports.TurnID, string, string) error {
	return nil
}

func (f *fakes) Finish(context.Context, ports.RunID, ports.TurnID) (bool, error) {
	f.mu.Lock()
	f.finishes++
	done, hook := f.finishDone, f.onFinish
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return done, nil
}

func (f *fakes) TryFallback(ctx context.Context, _ ports.RunID, _ *ports.TurnID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fallbacks++
	g, ok := f.locks.TryLockBot("b")
	if ok {
		g.Unlock()
	}
	f.fallbackHeld = append(f.fallbackHeld, !ok)
	if f.fallbackErr != nil {
		return false, f.fallbackErr
	}
	if f.fallbackDone {
		f.turnOpen = false
	}
	return f.fallbackDone, nil
}

func (f *fakes) ClearTurnError(context.Context, ports.RunID, ports.BotID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	if f.clears <= len(f.clearErrs) {
		return f.clearErrs[f.clears-1]
	}
	return nil
}

func (f *fakes) ClientFor(context.Context, db.Run) (Pane, error) { return f, nil }

func (f *fakes) Read(context.Context, string, ports.PaneReadSource, uint32) (PaneRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return PaneRead{Text: f.paneText, Revision: 7}, nil
}

func (f *fakes) ReadStyled(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (PaneRead, error) {
	return f.Read(ctx, pane, source, lines)
}

func (f *fakes) ObserveClaudeScreen(ports.BotID, string) {}
func (f *fakes) ObserveCompaction(context.Context, ports.RunID, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compaction
}

func (f *fakes) BotStatusChanged(context.Context, ports.BotID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusPushed++
}

func (f *fakes) CaptureUsageNotices(context.Context, ports.BotID, ports.RunID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captured++
	return nil
}

func (f *fakes) Emit(_ context.Context, kind string, payload map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind != "turn_progress" {
		return errors.New("unexpected event " + kind)
	}
	f.emitted = append(f.emitted, payload)
	return nil
}

func (f *fakes) frames() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.emitted...)
}

type env struct {
	t     *testing.T
	s     *Service
	f     *fakes
	clock *portstest.FakeClock
	locks *appstate.BotLocks
	tasks *appstate.Background
}

func newEnv(t *testing.T) *env {
	t.Helper()
	locks := appstate.NewBotLocks()
	tasks := appstate.NewBackground()
	t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	f := &fakes{turnOpen: true, turnID: "t", status: "working", paneText: "reply:hi", locks: locks}
	clock := portstest.NewFakeClock(time.Now().UnixMilli())
	s := New(Deps{Clock: clock, Locks: locks, Tasks: tasks, State: f, Screen: f, Observed: f, Fallback: f, Effects: f,
		Interval: func(ports.RunID) time.Duration { return 10 * time.Millisecond }})
	return &env{t: t, s: s, f: f, clock: clock, locks: locks, tasks: tasks}
}

func (e *env) arm() { e.s.ArmProgress(context.Background(), "r", "b", "t") }

func (e *env) alive() bool { return e.s.Pollers().Has("r") }

func (e *env) tick() {
	e.t.Helper()
	waitFor(e.t, "poller sleeping", func() bool { return e.clock.Waiters() >= 1 || !e.alive() })
	if !e.alive() {
		return
	}
	e.clock.Advance(ProgressBackoffMax)
	waitFor(e.t, "poll finished", func() bool { return e.clock.Waiters() >= 1 || !e.alive() })
}

func (e *env) ticks(n int) {
	for i := 0; i < n; i++ {
		e.tick()
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func TestTheGapIsTheDocumentedFourFramesASecond(t *testing.T) {
	eq(t, ProgressMinGap*4, time.Second, "gap")
}

func TestARunThatHasNotEmittedYetGoesOutAtOnce(t *testing.T) {
	if !ProgressDue(nil, false) {
		t.Fatal("first frame held back")
	}
}

func TestAFrameInsideTheWindowIsHeldBack(t *testing.T) {
	zero := time.Duration(0)
	if ProgressDue(&zero, false) {
		t.Fatal("frame inside the window sent")
	}
}

func TestTheWindowOpensAgainOnceTheGapHasPassed(t *testing.T) {
	d := ProgressMinGap + time.Millisecond
	if !ProgressDue(&d, false) {
		t.Fatal("window still closed")
	}
}

func TestForceIgnoresTheBudget(t *testing.T) {
	zero := time.Duration(0)
	if !ProgressDue(&zero, true) {
		t.Fatal("force held back")
	}
}

func TestIdentifiesNoReplyNotices(t *testing.T) {
	for _, s := range []string{"（不需回覆）", "FYI 不用回覆", "不需要回复", "no reply needed", "please do not reply"} {
		if !IsNoReplyNotice(s) {
			t.Fatalf("%q not recognised", s)
		}
	}
	for _, s := range []string{"請回覆我", "reply please", ""} {
		if IsNoReplyNotice(s) {
			t.Fatalf("%q misread as a no-reply notice", s)
		}
	}
}

func TestIdleThresholdWaitsLongerWhenTheTurnHasSaidNothingOrIsStillWorking(t *testing.T) {
	eq(t, IdleThreshold(true, "idle"), IdlePolls, "said something, idle")
	eq(t, IdleThreshold(true, "working"), IdlePollsSilent, "herdr still says working")
	eq(t, IdleThreshold(false, "idle"), IdlePollsSilent, "nothing printed")
}

func TestBackoffDoublesToTheCapAndNeverOverflows(t *testing.T) {
	iv := 700 * time.Millisecond
	eq(t, ProgressBackoff(iv, 0), iv, "no failures")
	eq(t, ProgressBackoff(iv, 1), 2*iv, "one failure")
	eq(t, ProgressBackoff(iv, 6), ProgressBackoffMax, "capped at 30s")
	short := 100 * time.Millisecond
	eq(t, ProgressBackoff(short, 6), 64*short, "capped shift")
	eq(t, ProgressBackoff(short, 60), 64*short, "shift stays capped")
	eq(t, ProgressBackoff(time.Minute, 3), time.Minute, "interval above the cap is the floor")
	eq(t, ProgressBackoff(time.Duration(1<<62), 6), time.Duration(1<<62), "saturates")
}

func TestStallDeadlineWaitsOneSpoolScanForRemoteBots(t *testing.T) {
	eq(t, StallDeadlineSecs(false), uint64(12), "local")
	eq(t, StallDeadlineSecs(true), uint64(42), "remote")
}

func TestStallReasonStaysNeutralAndQuotesTheScreen(t *testing.T) {
	plain := StallReason(nil, false, 12)
	if !strings.Contains(plain, "12 秒") || !strings.Contains(plain, "請查看終端分頁") {
		t.Fatal(plain)
	}
	nudged := StallReason(nil, true, 12)
	if !strings.Contains(nudged, "補送一次 Enter") || !strings.Contains(nudged, "等 8 秒") {
		t.Fatal(nudged)
	}
	hinted := StallReason([]string{"Not logged in · /login"}, false, 12)
	if !strings.Contains(hinted, "Not logged in · /login") || !strings.Contains(hinted, "unlock-keychain") {
		t.Fatal(hinted)
	}
}

func TestStallHintLinesKeepEachMatchingLineOnce(t *testing.T) {
	got := StallHintLines("hello\n  Not logged in · /login \nnothing\nNot logged in · /login\n5-hour limit reached\n")
	eq(t, strings.Join(got, "|"), "Not logged in · /login|5-hour limit reached", "hints")
}

func TestProgressEmittedHoldsFramesInsideTheGapAndForgetsStaleRuns(t *testing.T) {
	clock := portstest.NewFakeClock(time.Now().UnixMilli())
	em := NewProgressEmitted()
	if !em.Allow(clock, "r", false) {
		t.Fatal("first frame held")
	}
	if em.Allow(clock, "r", false) {
		t.Fatal("second frame inside the gap sent")
	}
	if !em.Allow(clock, "r", true) {
		t.Fatal("force held")
	}
	clock.Advance(ProgressMinGap)
	if !em.Allow(clock, "r", false) {
		t.Fatal("window did not reopen")
	}
	em.Allow(clock, "other", false)
	clock.Advance(ProgressStale)
	em.Allow(clock, "third", false)
	eq(t, em.Len(), 1, "stale entries pruned")
}

func TestATransientInFlightReadErrorDoesNotEndThePoller(t *testing.T) {
	e := newEnv(t)
	e.f.turnErr = func(call int) error {
		if call == 1 {
			return errBusy
		}
		return nil
	}
	e.f.status = "idle"
	e.f.awaits = true
	e.f.fallbackDone = true
	e.arm()
	e.tick()
	if !e.alive() {
		t.Fatal("the poller gave up the turn on one unreadable poll")
	}
	e.ticks(int(IdlePolls) + 2)
	waitFor(t, "poller gone after fallback", func() bool { return !e.alive() })
	eq(t, e.f.fallbacks, 1, "idle fallback closed the turn once")
	eq(t, e.f.finishes, 1, "status restored on the way out")
}

func TestThePollerStopsOnceTheTurnIsReallyClosed(t *testing.T) {
	e := newEnv(t)
	e.f.finishDone = true
	e.arm()
	e.ticks(2)
	if !e.alive() {
		t.Fatal("the poller stopped while the turn was in flight")
	}
	e.f.mu.Lock()
	e.f.turnOpen = false
	e.f.mu.Unlock()
	e.tick()
	waitFor(t, "poller gone", func() bool { return !e.alive() })
}

func TestARunReadErrorIsRetriedAndLeavesOnePoller(t *testing.T) {
	e := newEnv(t)
	e.f.runErr = func(call int) error {
		if call == 1 {
			return errBusy
		}
		return nil
	}
	e.arm()
	e.ticks(3)
	if !e.alive() {
		t.Fatal("poller ended on a transient run read error")
	}
	eq(t, e.s.Pollers().Len(), 1, "pollers")
}

func TestABotThatCannotBeReadWhenThePollerStartsIsReadAgain(t *testing.T) {
	e := newEnv(t)
	e.f.botErr = func(call int) error {
		if call <= 2 {
			return errBusy
		}
		return nil
	}
	e.arm()
	e.ticks(3)
	if !e.alive() {
		t.Fatal("poller never started reading")
	}
	waitFor(t, "a frame once the bot is readable", func() bool { return len(e.f.frames()) > 0 })
}

func TestThePreviousTurnsErrorIsClearedOnceTheWriteGoesThrough(t *testing.T) {
	e := newEnv(t)
	e.f.clearErrs = []error{errBusy}
	e.arm()
	e.ticks(2)
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if e.f.clears < 2 {
		t.Fatalf("clear tried %d times, want a retry", e.f.clears)
	}
}

func TestAPIBotsAreNeverPolled(t *testing.T) {
	e := newEnv(t)
	e.s.d.State = apiBot{e.f}
	e.arm()
	if e.alive() {
		t.Fatal("armed a poller for an api bot")
	}
}

type apiBot struct{ *fakes }

func (a apiBot) Bot(_ context.Context, bot ports.BotID) (*db.Bot, error) {
	return &db.Bot{ID: bot, Kind: "claude-api"}, nil
}

func TestAChangedScreenIsPushedAsAFrameAndAnUnchangedOneIsNot(t *testing.T) {
	e := newEnv(t)
	e.arm()
	e.tick()
	waitFor(t, "first frame", func() bool { return len(e.f.frames()) == 1 })
	frame := e.f.frames()[0]
	eq(t, frame["text"], any("hi"), "text")
	eq(t, frame["revision"], any(uint64(7)), "revision")
	eq(t, frame["turn_id"], any("t"), "turn")
	e.clock.Advance(time.Second)
	e.ticks(3)
	eq(t, len(e.f.frames()), 1, "unchanged screen re-sent")
	e.f.mu.Lock()
	e.f.paneText = "reply:hi there"
	e.f.mu.Unlock()
	e.tick()
	waitFor(t, "second frame", func() bool { return len(e.f.frames()) == 2 })
}

func TestAFrameHeldByTheBudgetIsFlushedWhenThePollerEnds(t *testing.T) {
	e := newEnv(t)
	e.f.finishDone = true
	e.arm()
	e.tick()
	waitFor(t, "first frame", func() bool { return len(e.f.frames()) == 1 })
	e.f.mu.Lock()
	e.f.paneText = "reply:newer"
	e.f.mu.Unlock()
	e.s.d.Emitted.mu.Lock()
	e.s.d.Emitted.last["r"] = e.clock.MonoNow()
	e.s.d.Emitted.mu.Unlock()
	e.f.mu.Lock()
	e.f.turnOpen = false
	e.f.mu.Unlock()
	e.tick()
	waitFor(t, "poller gone", func() bool { return !e.alive() })
	frames := e.f.frames()
	if len(frames) != 1 {
		t.Fatalf("frames = %d: the closing poll sends no new frame", len(frames))
	}
}

func TestIdleFallbackRunsUnderTheBotLockAndNotBeforeTheThreshold(t *testing.T) {
	e := newEnv(t)
	e.f.status = "idle"
	e.f.awaits = true
	e.arm()
	e.ticks(int(IdlePolls))
	eq(t, e.f.fallbacks, 0, "fallback ran before the idle threshold")
	e.ticks(2)
	waitFor(t, "fallback", func() bool { e.f.mu.Lock(); defer e.f.mu.Unlock(); return e.f.fallbacks >= 1 })
	e.f.mu.Lock()
	held := e.f.fallbackHeld[0]
	e.f.mu.Unlock()
	if !held {
		t.Fatal("TryFallback ran without the bot lock")
	}
	if !e.alive() {
		t.Fatal("a fallback that left the turn in flight must keep the poller")
	}
}

func TestAFallbackErrorKeepsThePollerAndRestartsTheQuietCount(t *testing.T) {
	e := newEnv(t)
	e.f.status = "idle"
	e.f.awaits = true
	e.f.fallbackErr = errBusy
	e.arm()
	e.ticks(int(IdlePolls) + 2)
	if !e.alive() {
		t.Fatal("poller ended on a fallback error")
	}
	e.ticks(int(IdlePolls))
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if e.f.fallbacks != 2 {
		t.Fatalf("fallbacks = %d, want 2 (quiet restarts after each failure)", e.f.fallbacks)
	}
}

func TestABlockedGrokRunWithALimitNoticeIsCapturedOnceUntilItLeavesBlocked(t *testing.T) {
	e := newEnv(t)
	e.s.d.State = grokBot{e.f}
	e.f.status = "blocked"
	e.f.grokNotice = true
	e.arm()
	e.ticks(4)
	e.f.mu.Lock()
	eq(t, e.captured(), 1, "captured once while blocked")
	e.f.status = "working"
	e.f.mu.Unlock()
	e.ticks(2)
	e.f.mu.Lock()
	e.f.status = "blocked"
	e.f.mu.Unlock()
	e.ticks(2)
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	eq(t, e.captured(), 2, "captured again after the run left blocked")
}

func (e *env) captured() int { return e.f.captured }

type grokBot struct{ *fakes }

func (g grokBot) Bot(_ context.Context, bot ports.BotID) (*db.Bot, error) {
	return &db.Bot{ID: bot, Kind: "grok"}, nil
}

func TestRearmingReplacesTheOldPollerWithoutLeavingATail(t *testing.T) {
	e := newEnv(t)
	e.arm()
	e.tick()
	first := e.s.d.Pollers.entries["r"].gen
	e.arm()
	second := e.s.d.Pollers.entries["r"].gen
	if first == second {
		t.Fatal("the entry was not replaced")
	}
	e.tick()
	if !e.alive() {
		t.Fatal("the replaced poller's exit removed the new one")
	}
	eq(t, e.s.Pollers().Len(), 1, "pollers")
	e.f.mu.Lock()
	finishes := e.f.finishes
	e.f.mu.Unlock()
	eq(t, finishes, 0, "an aborted poller must not run its tail")
}

func TestShutdownStopsThePollerWithoutItsTail(t *testing.T) {
	e := newEnv(t)
	e.arm()
	e.tick()
	e.tasks.Stop()
	e.tasks.Wait()
	if e.alive() {
		t.Fatal("poller outlived shutdown")
	}
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	eq(t, e.f.finishes, 0, "shutdown ran the tail")
}

func TestThePollerGivesUpAfterFortyMinutes(t *testing.T) {
	e := newEnv(t)
	e.f.finishDone = true
	e.arm()
	waitFor(t, "sleeping", func() bool { return e.clock.Waiters() >= 1 })
	e.clock.Advance(ProgressMax + time.Second)
	waitFor(t, "poller gone", func() bool { return !e.alive() })
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	eq(t, e.f.finishes, 1, "tail ran")
}

func TestARearmDuringTheClosingFinishLeavesTheTailAndTheNewPollerAlone(t *testing.T) {
	e := newEnv(t)
	e.f.turnOpen = false
	e.f.finishDone = true
	rearmed := make(chan struct{})
	e.f.onFinish = func() {
		e.f.mu.Lock()
		first := e.f.finishes == 1
		e.f.mu.Unlock()
		if first {
			e.s.d.Pollers.Replace("r")
			close(rearmed)
		}
	}
	e.arm()
	waitFor(t, "sleeping", func() bool { return e.clock.Waiters() >= 1 })
	e.clock.Advance(ProgressBackoffMax)
	<-rearmed
	waitFor(t, "first poller task gone", func() bool { return len(e.tasks.Unfinished()) == 0 })
	eq(t, e.s.Pollers().Len(), 1, "the re-armed entry was removed")
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	eq(t, e.f.finishes, 1, "the superseded poller ran its tail")
	eq(t, len(e.f.emitted), 0, "the superseded poller flushed")
}

func TestAPanickingPollerLeavesNoRegistryEntry(t *testing.T) {
	e := newEnv(t)
	e.f.panicLive = true
	e.arm()
	waitFor(t, "sleeping", func() bool { return e.clock.Waiters() >= 1 })
	e.clock.Advance(ProgressBackoffMax)
	waitFor(t, "registry cleared", func() bool { return !e.alive() })
}

func (e *env) setRetry(attempt, status int, retrying bool) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	e.f.retry, e.f.retrying = classify.UpstreamRetry{Status: status, Attempt: attempt, Max: 300}, retrying
}

func (e *env) outageCount() int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return len(e.f.outages)
}

func TestASustained5xxRetryLoopIsReportedOncePerEpisodeAndClearsWhenTheRowGoes(t *testing.T) {
	e := newEnv(t)
	e.arm()
	e.setRetry(2, 503, true)
	e.ticks(2)
	eq(t, e.outageCount(), 0, "below the attempt threshold")
	e.setRetry(23, 503, true)
	e.ticks(2)
	eq(t, e.outageCount(), 1, "sustained retry reported")
	e.setRetry(24, 503, true)
	e.ticks(2)
	eq(t, e.outageCount(), 1, "same episode reported again")
	e.setRetry(0, 0, false)
	e.ticks(2)
	e.setRetry(4, 529, true)
	e.ticks(2)
	eq(t, e.outageCount(), 2, "new episode after the row went away")
	e.setRetry(40, 429, true)
	e.ticks(2)
	e.setRetry(41, 503, true)
	e.ticks(2)
	eq(t, e.outageCount(), 3, "a 4xx row ends the episode")
}

func TestA4xxRetryLoopIsNeverAnOutage(t *testing.T) {
	e := newEnv(t)
	e.arm()
	e.setRetry(50, 429, true)
	e.ticks(3)
	eq(t, e.outageCount(), 0, "429 loop")
}
