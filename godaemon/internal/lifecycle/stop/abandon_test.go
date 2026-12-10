package stop

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAbandoningAnInFlightTurnFailsItNotesItAndClearsAgyBusy(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.exec("UPDATE turns SET delivery='unknown' WHERE id=?", turn)
	if err := e.s.AbandonTurn(bg, turn); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "failed" || e.delivery(turn) != "failed" || e.notes(turn) != "turn abandoned by user" {
		t.Fatalf("status=%s delivery=%s notes=%q", e.status(turn), e.delivery(turn), e.notes(turn))
	}
	if strings.Join(e.w.agyCleared, ",") != "r" || strings.Join(e.w.events, ",") != "message:turn abandoned by user,turn:t1" {
		t.Fatalf("agy=%v events=%v", e.w.agyCleared, e.w.events)
	}
}

func TestAbandonOfACompletedUnknownDeliveryTurnIsANoopConflict(t *testing.T) {
	for _, status := range []string{"completed", "completed_fallback"} {
		e := newEnv(t)
		turn := e.turn("t1", status)
		e.exec("UPDATE turns SET delivery='unknown', completed_at='done' WHERE id=?", turn)
		e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','c',?,'assistant','already complete','hook','t')", turn)
		err := e.s.AbandonTurn(bg, turn)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "turn is neither in-flight nor of unknown delivery" || lc.Body["turn_id"] != turn {
			t.Fatalf("%s: %#v", status, err)
		}
		if e.status(turn) != status || e.delivery(turn) != "unknown" || e.str("SELECT completed_at FROM turns WHERE id=?", turn) != "done" {
			t.Fatalf("%s: turn changed", status)
		}
		if n := e.str("SELECT COUNT(*) FROM messages WHERE conversation_id='c'"); n != "1" || len(e.w.events) != 0 || len(e.w.agyCleared) != 0 {
			t.Fatalf("%s: messages=%s events=%v", status, n, e.w.events)
		}
	}
}

func TestAbandonOfAnUnknownTurnIsNotFound(t *testing.T) {
	e := newEnv(t)
	err := e.s.AbandonTurn(bg, "nope")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcNotFound || lc.Message != "turn" {
		t.Fatalf("%#v", err)
	}
}

func TestAbandonSQLIsRustsWordForWord(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/poller.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{sqlAbandonConversation, sqlAbandonBot, `"` + abandonRefusal + `"`, `"` + abandonWhy + `"`, `"` + abandonNote + `"`} {
		if !strings.Contains(string(src), q) {
			t.Fatalf("poller.rs abandon_turn no longer has %s", q)
		}
	}
}
