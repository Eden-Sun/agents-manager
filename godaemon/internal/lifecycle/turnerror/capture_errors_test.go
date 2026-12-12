package turnerror_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type failingTurnChange struct{ *captureHost }

func (failingTurnChange) TurnChanged(context.Context, ports.TurnID) error {
	return errors.New("turn event lost")
}

func TestARunWhoseBotRowIsGoneIsNotCaptured(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight)
	w.exec("DELETE FROM bots WHERE id='b1'")
	if ok, err := w.capture("r1"); err != nil || ok {
		t.Fatal(ok, err)
	}
	if w.one("SELECT COUNT(*) FROM messages") != "0" || len(w.host.panes) != 0 {
		t.Fatal("nothing is read or written for a bot that no longer exists")
	}
}

func TestReadFailuresBeforeTheScreenAreErrors(t *testing.T) {
	for name, break_ := range map[string]string{
		"bots":          "ALTER TABLE bots RENAME TO bots_gone",
		"conversations": "ALTER TABLE conversations RENAME TO conversations_gone",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight)
			w.exec(break_)
			if ok, err := w.capture("r1"); err == nil || ok {
				t.Fatal("an unreadable table is an error, not a quiet no-op", ok, err)
			}
			if len(w.host.panes) != 0 {
				t.Fatal("the screen is not read when the facts are unknown")
			}
		})
	}
}

func TestWriteFailuresLeaveNothingBehindAndAreErrors(t *testing.T) {
	cases := []struct {
		name, kind, turns, trigger string
	}{
		{"turn_error", "claude", inFlight,
			"CREATE TRIGGER refuse BEFORE UPDATE OF turn_error ON runs BEGIN SELECT RAISE(ABORT, 'injected'); END"},
		{"partial reply", "codex",
			`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES ('t1','c1','r1','web','in_flight','ok','2026-10-01T00:00:00.000Z','跑一下測試');`,
			"CREATE TRIGGER refuse BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT, 'injected'); END"},
		{"fail the turn", "claude", inFlight,
			"CREATE TRIGGER refuse BEFORE UPDATE OF status ON turns BEGIN SELECT RAISE(ABORT, 'injected'); END"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, c.kind, "› 跑一下測試\n\n• 已找到失敗位置。\n• "+cutLine+"\n", c.turns)
			w.exec(c.trigger)
			if ok, err := w.capture("r1"); err == nil || !strings.Contains(err.Error(), "injected") || ok {
				t.Fatal(ok, err)
			}
			if w.one("SELECT COUNT(*) FROM messages") != "0" || w.one("SELECT COALESCE(turn_error,'') FROM runs WHERE id='r1'") != "" || w.one("SELECT status FROM turns WHERE id='t1'") != "in_flight" {
				t.Fatal("the mark, the messages and the turn are one transaction")
			}
			if len(w.host.added)+len(w.host.changed)+len(w.host.cleared)+w.host.status != 0 {
				t.Fatal("nothing is announced", w.host.added, w.host.changed, w.host.cleared, w.host.status)
			}
		})
	}
}

func TestAConversationThatCannotBeCreatedIsAnError(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", "DELETE FROM conversations;")
	w.exec("CREATE TRIGGER refuse BEFORE INSERT ON conversations BEGIN SELECT RAISE(ABORT, 'injected'); END")
	if ok, err := w.capture("r1"); err == nil || !strings.Contains(err.Error(), "injected") || ok {
		t.Fatal(ok, err)
	}
	if w.one("SELECT COUNT(*) FROM messages") != "0" || w.one("SELECT COALESCE(turn_error,'') FROM runs WHERE id='r1'") != "" {
		t.Fatal("nothing recorded without a conversation")
	}
	if _, err := turnerror.EnsureConversation(context.Background(), w.store, "b1"); err == nil {
		t.Fatal("EnsureConversation reports the refused insert")
	}
}

func TestATurnEventThatCannotBeSentIsAnErrorAfterTheCommit(t *testing.T) {
	w := newWorld(t, "claude", "⏺ "+cutLine+"\n", inFlight)
	ok, err := turnerror.Capture(context.Background(), w.store, failingTurnChange{w.host}, "b1", "r1")
	if ok || err == nil || err.Error() != "turn event lost" {
		t.Fatal(ok, err)
	}
	if w.one("SELECT status FROM turns WHERE id='t1'") != "failed" || len(w.host.added) != 1 {
		t.Fatal("the capture itself stands")
	}
	if w.host.status != 0 {
		t.Fatal("the bot status is not announced after a failed turn event")
	}
}

func TestAnAgyBusyClearFailureDoesNotUndoTheCapture(t *testing.T) {
	w := newWorld(t, "agy", "⏺ "+cutLine+"\n", inFlight)
	h := &busyFails{captureHost: w.host}
	ok, err := turnerror.Capture(context.Background(), w.store, h, "b1", "r1")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if !h.tried || len(w.host.changed) != 1 || w.host.status != 1 {
		t.Fatal("a busy-clear failure is logged and the events still go out", h.tried, w.host.changed, w.host.status)
	}
}

type busyFails struct {
	*captureHost
	tried bool
}

func (b *busyFails) ClearAgyBusyForFailedTurn(context.Context, ports.TurnID) error {
	b.tried = true
	return errors.New("busy store down")
}

var _ turnerror.CaptureHost = (*busyFails)(nil)
