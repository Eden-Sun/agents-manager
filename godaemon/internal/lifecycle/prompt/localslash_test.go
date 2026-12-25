package prompt

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/owed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestIssue2560ClaudeLocalSlashCommandClosesItsTurnAndFreesTheBot(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	out, err := e.o.Prompt(bg(), "b", "/remote-control", "rc-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unverified")
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "completed")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system' AND content LIKE '%/remote-control%'", out.TurnID), int64(1))
	eq(t, strings.Join(e.sf.delivered, ","), out.TurnID+"|ok")
	eq(t, len(e.f.lateProof), 0, e.f.lateProof)
	eq(t, len(e.f.armed), 0, e.f.armed)
	eq(t, strings.Join(e.f.flushes, ","), "queued")

	e.f.result = delivery.Delivered{Kind: delivery.Submitted}
	next, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "after-rc")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, next.Delivery, "ok")
}

func TestIssue2560MuseClaudeLocalSlashCommandClosesItsTurnAndFreesTheBot(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "muse-claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	out, err := e.o.Prompt(bg(), "b", "/remote-control", "rc-muse")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unverified")
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "completed")
	eq(t, len(e.f.lateProof), 0, e.f.lateProof)
	eq(t, len(e.f.armed), 0, e.f.armed)
	eq(t, strings.Join(e.f.flushes, ","), "queued")
}

func TestIssue2560UnconfirmedLocalSlashCommandIsClosedAsUnknownWithoutResend(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ /remote-control\n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "still_in_box"}
	out, err := e.o.Prompt(bg(), "b", "/remote-control", "rc-2")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unknown")
	eq(t, len(e.sf.closed), 1, e.sf.closed)
	eq(t, strings.HasPrefix(e.sf.closed[0], out.TurnID+"|unknown|"), true, e.sf.closed)
	eq(t, strings.Contains(e.sf.closed[0], "still_in_box"), true, e.sf.closed)
	eq(t, len(e.sf.delivered), 0, e.sf.delivered)
	eq(t, len(e.f.lateProof), 0, e.f.lateProof)
	eq(t, strings.Join(e.f.flushes, ","), "queued")
}

func TestIssue2560OrdinarySlashPromptsKeepTheNormalReplyPath(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	out, err := e.o.Prompt(bg(), "b", "/review the diff", "review-1")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unknown")
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "in_flight")
	eq(t, strings.Join(e.f.lateProof, ","), out.TurnID)
}

func TestClaude347RemoteControlWithMessageKeepsTheNormalReplyPath(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	out, err := e.o.Prompt(bg(), "b", "/remote-control hello world", "rc-msg")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.Delivery, "unknown")
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "in_flight")
	eq(t, strings.Join(e.f.lateProof, ","), out.TurnID)
}

func TestClaude347RemoteControlOffClosesItsTurn(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"claude", "muse-claude"} {
		e := newOrchEnv(t, kind)
		e.client.setScreen("❯ \n")
		e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
		out, err := e.o.Prompt(bg(), "b", "/remote-control off", "rc-off-"+kind)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, out.Delivery, "unverified")
		eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", out.TurnID), "completed")
		eq(t, len(e.f.lateProof), 0, e.f.lateProof)
	}
}

type noOwedHooks struct{ *storeFakes }

func (noOwedHooks) ArmAfterOwedWrite(context.Context, ports.RunID, ports.BotID, ports.TurnID) {}
func (noOwedHooks) PutBack(context.Context, ports.BotID, string, ports.TurnID, string, string) error {
	return nil
}
func (noOwedHooks) ReleaseClaim(context.Context, ports.BotID, ports.TurnID, string) error { return nil }

type completedTurns struct {
	store *db.CoreStore
	done  []string
}

func (c *completedTurns) EmitTurn(ctx context.Context, turn ports.TurnID) {
	var t *db.Turn
	_ = c.store.Read(func(q db.CoreConn) (err error) {
		t, err = db.Fetch[db.Turn](ctx, q, string(turn))
		return err
	})
	if t != nil && t.Status == "completed" {
		c.done = append(c.done, t.ID)
	}
}
func (*completedTurns) EmitMessageAdded(context.Context, ports.BotID, db.Message) {}

func TestAnOwedDirectLocalSlashDeliveryClosesTheTurnWithoutTypingAgain(t *testing.T) {
	t.Parallel()
	e := newOrchEnv(t, "claude")
	e.client.setScreen("❯ \n")
	events := &completedTurns{store: e.store}
	hooks := noOwedHooks{e.sf}
	svc, err := owed.New(owed.Deps{Store: e.store, Locks: appstate.NewBotLocks(), Clock: &autoClock{}, Tasks: e.sf, Marker: e.o.d.Prompts, LateProof: hooks, Queue: hooks, Events: events})
	if err != nil {
		t.Fatal(err)
	}
	e.o.d.Owed, e.o.d.Prompts.d.Owed = svc, svc
	e.f.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}
	rawExec(t, e.path, "CREATE TRIGGER lost BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='ok' BEGIN SELECT RAISE(ABORT,'lost'); END")
	if _, err := e.o.Prompt(bg(), "b", "/remote-control", "rc-lost"); lcKind(err) != ports.LcUncommitted {
		t.Fatal(err)
	}
	rawExec(t, e.path, "DROP TRIGGER lost")
	turn := scalarString(t, e.store, "SELECT id FROM turns WHERE client_request_id=?", "rc-lost")
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", turn), "in_flight")

	eq(t, svc.SettleLocked(bg(), "b"), error(nil))
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id=?", turn), "completed")
	eq(t, strings.Join(events.done, ","), turn)
	eq(t, e.f.called("execute"), 1, e.f.calls)

	e.f.result = delivery.Delivered{Kind: delivery.Submitted}
	next, err := e.o.Prompt(bg(), "b", "Reply with PONG please", "after-lost")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, next.Delivery, "ok")
	eq(t, e.f.called("execute"), 2, e.f.calls)
}
