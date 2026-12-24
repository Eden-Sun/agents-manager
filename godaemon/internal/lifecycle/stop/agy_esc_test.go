package stop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func agyScreen(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "agyscreen", "testdata", "esc_1_6_4", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func agyBusy(t *testing.T, afterEsc ...string) (*env, string) {
	t.Helper()
	e, turn := busy(t)
	e.exec("UPDATE bots SET kind='agy' WHERE id='b'")
	for _, name := range afterEsc {
		e.h.afterEsc = append(e.h.afterEsc, agyScreen(t, name))
	}
	return e, turn
}

func TestAnAgyInterruptIsSettledOnceTheScreenShowsItStopped(t *testing.T) {
	for name, screens := range map[string][]string{
		"plain turn": {"plain_interrupted"},
		"shell mode": {"shell_interrupted"},
	} {
		t.Run(name, func(t *testing.T) {
			e, turn := agyBusy(t, screens...)
			if err := e.interrupt(); err != nil || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || e.escs() != 1 {
				t.Fatal(err, e.status(turn), e.escs())
			}
		})
	}
}

func TestAnAgyEscThatOnlyUnfocusedAnItemIsPressedAgain(t *testing.T) {
	e, turn := agyBusy(t, "item_unfocused_still_running", "item_interrupted")
	if err := e.interrupt(); err != nil || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || e.escs() != 2 {
		t.Fatal(err, e.status(turn), e.escs())
	}
}

func TestAnAgyTurnThatKeepsRunningIsNotSettledAndSaysSo(t *testing.T) {
	e, turn := agyBusy(t, "plain_running", "plain_running", "plain_running", "plain_running")
	body := reason(t, e.interrupt(), ports.LcConflict)
	if body["reason"] != "interrupt_unconfirmed" || body["esc_presses"] != agyEscPresses || body["esc_sent"] != true {
		t.Fatalf("%v", body)
	}
	if e.status(turn) != "in_flight" || e.escs() != agyEscPresses {
		t.Fatal(e.status(turn), e.escs())
	}
}

func TestAnAgyScreenThatCannotBeReadDoesNotSettleOrPressAgain(t *testing.T) {
	e, turn := agyBusy(t)
	reason(t, e.interrupt(), ports.LcConflict)
	if e.status(turn) != "in_flight" || e.escs() != 1 {
		t.Fatal(e.status(turn), e.escs())
	}
}

func TestAForceAbortOfAnAgyTurnThatKeepsRunningLeavesItInFlight(t *testing.T) {
	e, turn := agyBusy(t, "plain_running", "plain_running", "plain_running")
	out, err := e.s.AbortTurns(bg, "b", nil)
	if err != nil || !out.KeysSent || out.KeyError == nil || len(out.Aborted) != 0 || e.status(turn) != "in_flight" || e.escs() != agyEscPresses {
		t.Fatal(err, out, e.status(turn), e.escs())
	}
	e2, turn2 := agyBusy(t, "item_unfocused_still_running", "item_interrupted")
	out, err = e2.s.AbortTurns(bg, "b", nil)
	if err != nil || out.KeyError != nil || len(out.Aborted) != 1 || e2.status(turn2) != "failed" || e2.escs() != 2 {
		t.Fatal(err, out, e2.status(turn2), e2.escs())
	}
}
