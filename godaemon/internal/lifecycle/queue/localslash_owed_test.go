package queue

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/owed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type owedMarks struct{ e *env }

func (m owedMarks) MarkDelivery(ctx context.Context, turn string, r DeliveryRecord, _ string) error {
	return m.e.f.DeliveredOwed(ctx, "b", turn, r)
}

func (owedMarks) ArmAfterOwedWrite(context.Context, ports.RunID, ports.BotID, ports.TurnID) {}

func failedLocalSlashWrite(t *testing.T, prompt string) (*env, *owed.Service) {
	t.Helper()
	e := newEnv(t)
	svc, err := owed.New(owed.Deps{Store: e.store, Locks: e.locks, Clock: e.clock, Tasks: e.tasks, Marker: owedMarks{e}, LateProof: owedMarks{e}, Queue: e.s, Events: e.m})
	if err != nil {
		t.Fatal(err)
	}
	e.s.d.Owed = svc
	e.exec("UPDATE turns SET prompt_text=? WHERE id='q'", prompt)
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, queue_class, created_at) VALUES ('q2','c','web','queued','pending','next','relay','2026-01-01T00:00:01.000Z')")
	e.exec("CREATE TRIGGER lost BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='ok' BEGIN SELECT RAISE(ABORT,'lost'); END")
	if err := e.flushErr(); err == nil {
		t.Fatal("the delivery write was not lost")
	}
	e.exec("DROP TRIGGER lost")
	e.expect("q", "in_flight/pending/r")
	e.expect("q2", "queued/pending/-")
	return e, svc
}

func settleOwed(t *testing.T, e *env, svc *owed.Service) {
	t.Helper()
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	if err := svc.SettleLocked(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
}

func TestAnOwedLocalSlashDeliveryClosesTheTurnAndSendsTheNextMessage(t *testing.T) {
	e, svc := failedLocalSlashWrite(t, "/remote-control")
	e.f.autoFlush = true
	settleOwed(t, e, svc)
	eventually(t, "the next message is sent", func() bool { return e.state("q2") == "in_flight/ok/r" })
	e.stopTasks()
	e.expect("q", "completed/ok/r")
	if got := e.f.typed; len(got) != 2 || got[0] != "/remote-control" || got[1] != "next" {
		t.Fatal("typed", got)
	}
	if e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='q' AND role='system'") != "1" || svc.Owes("b") != 0 {
		t.Fatal("note or debt")
	}
}

func TestAnOwedLocalSlashDeliveryLeavesAClosedOrMovedTurnAlone(t *testing.T) {
	for name, tc := range map[string]struct{ change, want string }{
		"closed":      {"UPDATE turns SET status='failed' WHERE id='q'", "failed/ok/r"},
		"another run": {"UPDATE turns SET run_id='r2' WHERE id='q'", "in_flight/ok/r2"},
	} {
		t.Run(name, func(t *testing.T) {
			e, svc := failedLocalSlashWrite(t, "/remote-control")
			e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','b','exited','idle','t')")
			e.exec(tc.change)
			settleOwed(t, e, svc)
			e.stopTasks()
			e.expect("q", tc.want)
			if e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='q' AND role='system'") != "0" || svc.Owes("b") != 0 {
				t.Fatal("the turn was touched")
			}
			if n := len(e.f.typed); n == 0 || slices.Contains(e.f.typed[1:], "/remote-control") {
				t.Fatal("typed", e.f.typed)
			}
		})
	}
}

func TestAnOwedOrdinaryDeliveryStaysInFlight(t *testing.T) {
	e, svc := failedLocalSlashWrite(t, "ping")
	settleOwed(t, e, svc)
	e.stopTasks()
	e.expect("q", "in_flight/ok/r")
	e.expect("q2", "queued/pending/-")
}

func TestAnOwedLocalSlashCloseThatFailsIsRetried(t *testing.T) {
	e, svc := failedLocalSlashWrite(t, "/remote-control")
	e.exec("CREATE TRIGGER stuck BEFORE UPDATE OF status ON turns WHEN NEW.status='completed' BEGIN SELECT RAISE(ABORT,'stuck'); END")
	if err := svc.SettleLocked(context.Background(), "b"); err == nil || svc.Owes("b") != 1 {
		t.Fatal("the close must stay owed", err)
	}
	e.exec("DROP TRIGGER stuck")
	settleOwed(t, e, svc)
	e.stopTasks()
	e.expect("q", "completed/ok/r")
}
