package live

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type l2TUI struct {
	*scriptedTUI
	reads  int
	onRead func(n int)
}

func (s *l2TUI) ReadStyled(ctx context.Context, pane string) (Snapshot, error) {
	s.reads++
	if s.onRead != nil {
		s.onRead(s.reads)
	}
	return s.scriptedTUI.ReadStyled(ctx, pane)
}

type l2Hooks struct {
	*relayHooks
	screens *l2TUI
	dismiss func() (bool, error)
}

func (h *l2Hooks) ScreensFor(context.Context, db.Run) (Screens, string, bool) {
	return h.screens, "pane", true
}

func (h *l2Hooks) DismissCompletion(context.Context, Screens, string, string, string, string) (bool, error) {
	if h.dismiss == nil {
		return true, nil
	}
	return h.dismiss()
}

func l2Relay(t *testing.T, steps ...readStep) (*Relay, *db.CoreStore, *l2Hooks) {
	t.Helper()
	r, store, h := newRelayFixture(t)
	tui := &l2TUI{scriptedTUI: newScriptedTUI("pane", steps...)}
	hooks := &l2Hooks{relayHooks: h, screens: tui}
	r.hooks = hooks
	return r, store, hooks
}

func TestARunThatChangedSinceTheFirstLookGetsNoEnter(t *testing.T) {
	for name, change := range map[string]string{
		"run ended":        "UPDATE runs SET state='exited', ended_at='2026-12-12T00:00:00.000Z' WHERE id='r'",
		"run is stopping":  "UPDATE runs SET state='stopping' WHERE id='r'",
		"pane moved":       "UPDATE runs SET pane_id='pane-2' WHERE id='r'",
		"herdr session":    "UPDATE runs SET herdr_session='other' WHERE id='r'",
		"native session":   "UPDATE runs SET native_session_id='native-2' WHERE id='r'",
		"agent is working": "UPDATE runs SET agent_status='working' WHERE id='r'",
		"turn closed":      "UPDATE turns SET status='completed', completed_at='2026-12-12T00:00:00.000Z' WHERE run_id='r'",
	} {
		t.Run(name, func(t *testing.T) {
			r, store, h := l2Relay(t, readStep{text: claudeComposer(relayText)})
			turn := openRelayTurn(t, r, store, "s", relayText)
			w := relayWatchFor("r", turn, time.Now())
			at := time.Now()
			if got := r.Step(context.Background(), w, at); got != StepWaiting {
				t.Fatalf("first look: %v", got)
			}
			h.screens.onRead = func(n int) {
				if n == 3 {
					relayExec(t, store, change)
				}
			}
			if got := r.Step(context.Background(), w, at.Add(NudgeAfter)); got != StepDone {
				t.Fatalf("step = %v, want the watch to end", got)
			}
			if h.screens.reads != 3 || len(h.screens.keys()) != 0 {
				t.Fatalf("reads=%d keys=%v", h.screens.reads, h.screens.keys())
			}
		})
	}
}

func TestAnUnreadableScreenIsWaitedOnAndStartsTheHoldOver(t *testing.T) {
	held, unreadable := readStep{text: claudeComposer(relayText)}, readStep{err: true}
	r, store, h := l2Relay(t, held, unreadable, held, held, held)
	turn := openRelayTurn(t, r, store, "s", relayText)
	ctx, t0 := context.Background(), time.Now()
	w := relayWatchFor("r", turn, t0)
	for i, want := range []StepKind{StepWaiting, StepWaiting, StepWaiting} {
		if got := r.Step(ctx, w, t0.Add(time.Duration(i)*NudgeAfter)); got != want {
			t.Fatalf("look %d: %v, want %v", i, got, want)
		}
	}
	if len(h.screens.keys()) != 0 {
		t.Fatalf("an unreadable look did not restart the hold: %v", h.screens.keys())
	}
	if got := r.Step(ctx, w, t0.Add(3*NudgeAfter)); got != StepNudged || len(h.screens.keys()) != 1 {
		t.Fatalf("held long enough again: %v keys=%v", got, h.screens.keys())
	}
}

func TestAScreenLostAtTheRecheckGetsNoEnter(t *testing.T) {
	held := readStep{text: claudeComposer(relayText)}
	r, _, h := l2Relay(t, held, held, readStep{err: true})
	ctx, t0 := context.Background(), time.Now()
	w := relayWatchFor("r", "", t0)
	r.Step(ctx, w, t0)
	if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepWaiting || len(h.screens.keys()) != 0 {
		t.Fatalf("step %v keys %v", got, h.screens.keys())
	}
}

func TestARelayedPromptWithAnEditedTailIsNeverSubmitted(t *testing.T) {
	for _, box := range []string{relayText + "，順便看 log", "請再打一次臺產，看 errorCode 的值是不是零"} {
		r, store, h := l2Relay(t, readStep{text: claudeComposer(box)})
		turn := openRelayTurn(t, r, store, "s", relayText)
		ctx, t0 := context.Background(), time.Now()
		w := relayWatchFor("r", turn, t0)
		for _, after := range []time.Duration{0, NudgeAfter, 2 * NudgeAfter, 10 * NudgeAfter} {
			if got := r.Step(ctx, w, t0.Add(after)); got != StepWaiting {
				t.Fatalf("%q after %s: %v", box, after, got)
			}
		}
		if len(h.screens.keys()) != 0 {
			t.Fatalf("%q was submitted: %v", box, h.screens.keys())
		}
	}
}

func TestAnOpenCompletionMenuHoldsTheEnterBack(t *testing.T) {
	for name, answer := range map[string]func() (bool, error){
		"still open": func() (bool, error) { return false, nil },
		"unreadable": func() (bool, error) { return false, errUnreadable },
	} {
		r, _, h := l2Relay(t, readStep{text: claudeComposer(relayText)})
		h.dismiss = answer
		ctx, t0 := context.Background(), time.Now()
		w := relayWatchFor("r", "", t0)
		r.Step(ctx, w, t0)
		if got := r.Step(ctx, w, t0.Add(NudgeAfter)); got != StepWaiting || len(h.screens.keys()) != 0 {
			t.Fatalf("%s: step %v keys %v", name, got, h.screens.keys())
		}
	}
}
