package apierrnudge

import (
	"context"
	"errors"
	"testing"
	"time"
)

type captureResult struct {
	ok  bool
	err error
}

type fake struct {
	captured   bool
	captures   []captureResult
	calls      int
	sleepFails bool
	sleeps     int
	lockErr    error
	locks      int
	unlocked   int
	facts      ArmFacts
	factsErr   error
	in         VerdictInput
	inErr      error
	queueErr   error
	queued     []string
	flushed    int
}

func (f *fake) service() *Service {
	return NewService(Deps{
		State: New(),
		Sleep: func(context.Context, time.Duration) bool {
			f.sleeps++
			return !f.sleepFails
		},
		Now: func() time.Time { return time.Unix(1_790_000_000, 0) },
		LockBot: func(context.Context, string) (func(), error) {
			f.locks++
			if f.lockErr != nil {
				return nil, f.lockErr
			}
			return func() { f.unlocked++ }, nil
		},
		Capture: func(context.Context, string, string) (bool, error) {
			f.calls++
			if len(f.captures) > 0 {
				r := f.captures[0]
				f.captures = f.captures[1:]
				return r.ok, r.err
			}
			return f.captured, nil
		},
		ArmFacts: func(context.Context, string, string) (*ArmFacts, error) {
			if f.factsErr != nil {
				return nil, f.factsErr
			}
			c := f.facts
			return &c, nil
		},
		VerdictInput: func(context.Context, string, Armed) (VerdictInput, error) { return f.in, f.inErr },
		QueueNudge: func(_ context.Context, _ string, _ string, crid string) (string, error) {
			if f.queueErr != nil {
				return "", f.queueErr
			}
			f.queued = append(f.queued, crid)
			return "n1", nil
		},
		FlushQueue: func(string) { f.flushed++ },
	})
}

func TestAnApiStopFailureWithAConnectionLostLineQueuesAContinueNudge(t *testing.T) {
	line := "API Error: Connection lost mid-response. Please try again."
	f := &fake{captured: true, facts: ArmFacts{BotKind: "claude", TurnError: &line, TurnID: "t1"}}
	last := "t1"
	f.in = VerdictInput{Run: &RunView{ID: "r1", State: "running", AgentStatus: "idle", TurnError: &line}, LastTurnID: &last}
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if run, ok := s.d.State.PendingCapture("b"); !ok || run != "r1" {
		t.Fatal("a StopFailure leaves a pending capture for its run")
	}
	if !s.CaptureAfterStopFailure(context.Background(), "b", "r1", []time.Duration{0}) {
		t.Fatal("the error line on screen arms the nudge")
	}
	if _, ok := s.d.State.PendingCapture("b"); ok {
		t.Fatal("the capture is done")
	}
	if !s.Check(context.Background(), "b") || len(f.queued) != 1 || f.queued[0] != CRIDPrefix+"t1" || f.flushed != 1 {
		t.Fatal(f.queued, f.flushed)
	}
}

func TestAStopFailureWithoutAnErrorLineIsNotNudged(t *testing.T) {
	f := &fake{}
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if s.CaptureAfterStopFailure(context.Background(), "b", "r1", []time.Duration{0, 0}) {
		t.Fatal("no error line, no nudge")
	}
	if _, ok := s.d.State.PendingCapture("b"); ok {
		t.Fatal("the pending capture is dropped")
	}
	if s.Check(context.Background(), "b") {
		t.Fatal("nothing armed")
	}
}

func TestAQuotaStopFailureIsNotNudged(t *testing.T) {
	line := "You've hit your session limit · resets 3pm"
	f := &fake{captured: true, facts: ArmFacts{BotKind: "claude", TurnError: &line, TurnID: "t1"}}
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	s.CaptureAfterStopFailure(context.Background(), "b", "r1", []time.Duration{0})
	if s.Check(context.Background(), "b") || len(f.queued) != 0 {
		t.Fatal("a quota line never arms a nudge", f.queued)
	}
}

func cutFake() *fake {
	line := "API Error: Connection lost mid-response. Please try again."
	last := "t1"
	return &fake{
		facts: ArmFacts{BotKind: "claude", TurnError: &line, TurnID: "t1"},
		in:    VerdictInput{Run: &RunView{ID: "r1", State: "running", AgentStatus: "idle", TurnError: &line}, LastTurnID: &last},
	}
}

func TestACaptureRetriesUntilTheErrorLineShowsUp(t *testing.T) {
	f := cutFake()
	f.captures = []captureResult{{false, errors.New("pane gone")}, {false, nil}, {true, nil}}
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if !s.CaptureAfterStopFailure(context.Background(), "b", "r1", CaptureDelays[:]) || f.calls != 3 {
		t.Fatal("an error or an empty read waits for the next delay", f.calls)
	}
	if f.unlocked != 3 {
		t.Fatal("every attempt releases the bot lock", f.unlocked)
	}
	if !s.d.State.StillArmed("b", "t1") {
		t.Fatal("a captured transient error arms the nudge")
	}
}

func TestACaptureGivesUpAfterTheLastDelay(t *testing.T) {
	f := cutFake()
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if s.CaptureAfterStopFailure(context.Background(), "b", "r1", CaptureDelays[:]) || f.calls != 4 {
		t.Fatal(f.calls)
	}
	if s.d.State.StillPending("b", "r1") {
		t.Fatal("the pending capture is dropped at the end")
	}
}

func TestACaptureStopsWhenItIsNoLongerPendingForThisRun(t *testing.T) {
	f := cutFake()
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	s.AfterStopFailure(context.Background(), "b", "r2")
	if s.CaptureAfterStopFailure(context.Background(), "b", "r1", CaptureDelays[:]) || f.calls != 0 || f.sleeps != 1 {
		t.Fatal("a newer StopFailure takes over at once", f.calls, f.sleeps)
	}
	if !s.d.State.StillPending("b", "r2") {
		t.Fatal("the newer run's capture stays pending")
	}
}

func TestACaptureStopsWhenTheBotLockOrTheWaitIsCancelled(t *testing.T) {
	f := cutFake()
	f.lockErr = context.Canceled
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if s.CaptureAfterStopFailure(context.Background(), "b", "r1", CaptureDelays[:]) || f.calls != 0 || f.locks != 1 {
		t.Fatal("no lock, no capture, no retry", f.calls, f.locks)
	}
	if !s.d.State.StillPending("b", "r1") {
		t.Fatal("a cancelled capture leaves the pending mark for whoever cancelled it")
	}
	g := cutFake()
	g.captured = true
	g.sleepFails = true
	s = g.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	if s.CaptureAfterStopFailure(context.Background(), "b", "r1", CaptureDelays[:]) || g.calls != 0 {
		t.Fatal("a cancelled wait stops before capturing", g.calls)
	}
}

func TestArmNeedsAClaudeBotATransientErrorAndATurn(t *testing.T) {
	cases := map[string]func(f *fake){
		"facts error": func(f *fake) { f.factsErr = errors.New("db") },
		"codex":       func(f *fake) { f.facts.BotKind = "codex" },
		"no error":    func(f *fake) { f.facts.TurnError = nil },
		"quota":       func(f *fake) { q := "You've hit your session limit · resets 5pm"; f.facts.TurnError = &q },
		"no turn":     func(f *fake) { f.facts.TurnID = "" },
	}
	for name, change := range cases {
		f := cutFake()
		change(f)
		s := f.service()
		s.Arm(context.Background(), "b", "r1")
		if _, armed := s.d.State.Take("b"); armed {
			t.Fatal(name)
		}
	}
}

func TestArmAcceptsMuseClaudeLikeClaude(t *testing.T) {
	f := cutFake()
	f.facts.BotKind = "muse-claude"
	s := f.service()
	s.Arm(context.Background(), "b", "r1")
	if !s.d.State.StillArmed("b", "t1") {
		t.Fatal("muse-claude arms like claude")
	}
}

func TestCheckSendsNothingWhenItCannotReadOrQueue(t *testing.T) {
	f := cutFake()
	f.inErr = errors.New("db")
	s := f.service()
	s.Arm(context.Background(), "b", "r1")
	if s.Check(context.Background(), "b") || len(f.queued) != 0 || f.flushed != 0 {
		t.Fatal("an unreadable verdict cancels")
	}
	g := cutFake()
	g.queueErr = errors.New("queue full")
	s = g.service()
	s.Arm(context.Background(), "b", "r1")
	if s.Check(context.Background(), "b") || g.flushed != 0 {
		t.Fatal("a nudge that was not queued is not flushed")
	}
	if s.Check(context.Background(), "b") {
		t.Fatal("a failed check is not retried by itself")
	}
}

func TestWithoutAGoroutineRunnerNothingIsSpawned(t *testing.T) {
	f := cutFake()
	f.captured = true
	s := f.service()
	s.AfterStopFailure(context.Background(), "b", "r1")
	s.Arm(context.Background(), "b", "r1")
	if f.calls != 0 || !s.d.State.StillPending("b", "r1") || !s.d.State.StillArmed("b", "t1") {
		t.Fatal("with Go unset the caller drives capture and check", f.calls)
	}
}
