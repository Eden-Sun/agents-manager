package apierrnudge

import (
	"context"
	"testing"
	"time"
)

type fake struct {
	captured bool
	facts    ArmFacts
	in       VerdictInput
	queued   []string
	flushed  int
}

func (f *fake) service() *Service {
	return NewService(Deps{
		State:   New(),
		Sleep:   func(context.Context, time.Duration) bool { return true },
		Now:     func() time.Time { return time.Unix(1_790_000_000, 0) },
		LockBot: func(context.Context, string) (func(), error) { return func() {}, nil },
		Capture: func(context.Context, string, string) (bool, error) { return f.captured, nil },
		ArmFacts: func(context.Context, string, string) (*ArmFacts, error) {
			c := f.facts
			return &c, nil
		},
		VerdictInput: func(context.Context, string, Armed) (VerdictInput, error) { return f.in, nil },
		QueueNudge: func(_ context.Context, _ string, _ string, crid string) (string, error) {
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
