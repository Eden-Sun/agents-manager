package stop

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type busyClearFails struct{ TurnSupport }

func (busyClearFails) ClearAgyBusy(context.Context, ports.RunID) error {
	return errors.New("busy flag unwritable")
}

func TestAnAbandonWhoseBusyClearFailsStillLeavesTheNoteAndTheTurnEvent(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.s.d.Turns = busyClearFails{e.s.d.Turns}
	if err := e.s.AbandonTurn(bg, turn); err == nil {
		t.Fatal("the busy-clear failure was not reported")
	}
	if e.status(turn) != "failed" || e.notes(turn) != abandonNote || !slices.Contains(e.w.events, "turn:"+turn) {
		t.Fatal(e.status(turn), e.notes(turn), e.w.events)
	}
}
