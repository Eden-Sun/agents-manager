package prompt

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	runDies     = "UPDATE runs SET state='exited', exit_reason='pane exited', ended_at='2026-02-01T00:00:00.000Z' WHERE id='r'"
	nextRun     = "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b','running','idle','w1:p2','t')"
	orphanedRun = "排隊中的這則沒有送出：run 已結束（pane exited），這顆 bot 已經沒有在跑，一併撤銷，不會再送。"
)

var notSentYet = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "pane_reused"}

func (e *orchEnv) sees(t *testing.T, kind, key, want string) {
	t.Helper()
	for _, ev := range e.sf.events {
		if ev.kind == kind && ev.payload[key] == any(want) {
			return
		}
	}
	t.Fatal("no event", kind, key, want, e.sf.events)
}

func (e *orchEnv) systemNotes(t *testing.T, turn string) string {
	t.Helper()
	return scalarString(t, e.store, "SELECT IFNULL(group_concat(content, '|'), '') FROM messages WHERE turn_id=? AND role='system'", turn)
}

func (e *orchEnv) noReplacement(t *testing.T) {
	t.Helper()
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns WHERE client_request_id LIKE 'queued-send-now:%'"), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers"), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE role='user' AND content='B'"), int64(1), "只有一份")
	eq(t, scalarString(t, e.store, "SELECT IFNULL(message_id,'-') FROM attachments WHERE id='att'"), "mb")
}

type onSteer struct {
	fn func() (queue.Delivered, error)
}

func (s onSteer) SteerDelivery(context.Context, ports.BotLockGuard, queue.RunClient, db.Run, db.Bot, string, queue.Plan) (queue.Delivered, error) {
	return s.fn()
}

func idleReplacing(t *testing.T) *orchEnv {
	t.Helper()
	e := newOrchEnv(t, "claude", threeEqual)
	e.client.setScreen("❯ \n")
	e.o.d.Attach = bindingAttach{e.f, e.store}
	return e
}

func unsentPaths(outcome func() (queue.Delivered, error), before func(*testing.T, *orchEnv)) map[string]func(*testing.T) *orchEnv {
	return map[string]func(*testing.T) *orchEnv{
		"idle": func(t *testing.T) *orchEnv {
			e := idleReplacing(t)
			e.f.executeFn = func(context.Context, Client, string) (delivery.Delivered, error) {
				before(t, e)
				return outcome()
			}
			return e
		},
		"interrupting": func(t *testing.T) *orchEnv {
			e := newReplacing(t)
			e.o.d.SendNow = queue.SendNow{Services: typeHook{e.sn, func() (queue.Typing, error) {
				before(t, e.orchEnv)
				d, err := outcome()
				return queue.Typing{Done: d}, err
			}}, Interruption: e.stop}
			return e.orchEnv
		},
		"claude steer": func(t *testing.T) *orchEnv {
			e, _ := newReplacingSteer(t)
			e.s.d.ClaudeSteer = onSteer{func() (queue.Delivered, error) { before(t, e.orchEnv); return outcome() }}
			return e.orchEnv
		},
		"codex steer": func(t *testing.T) *orchEnv {
			version := "0.160.0"
			e := newCodexSteer(t, &version, one())
			exec(t, e.store, threeEqual)
			e.f.executeFn = func(context.Context, Client, string) (delivery.Delivered, error) {
				before(t, e.orchEnv)
				return outcome()
			}
			return e.orchEnv
		},
	}
}

type typeHook struct {
	*snScript
	fn func() (queue.Typing, error)
}

func (h typeHook) TypeDeliveryText(context.Context, queue.RunClient, db.Run, db.Bot, string, queue.Ready) (queue.Typing, error) {
	return h.fn()
}

func TestAnUnsentMessageDoesNotOutliveTheRunItWasQueuedFor(t *testing.T) {
	t.Parallel()
	for name, open := range unsentPaths(func() (queue.Delivered, error) { return notSentYet, nil }, func(t *testing.T, e *orchEnv) {
		exec(t, e.store, runDies)
		exec(t, e.store, "UPDATE turns SET status='failed' WHERE status='in_flight' AND run_id='r'")
		exec(t, e.store, nextRun)
	}) {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
			eq(t, conflictReason(t, err), "superseded_run", err)
			eq(t, e.row(t, "qb"), "failed/failed/"+sameTime)
			eq(t, e.systemNotes(t, "qb"), orphanedRun)
			eq(t, e.userQueue(t), "A,C")
			e.noReplacement(t)
			e.sees(t, "resync", "turn_id", "qb")
			eq(t, strings.Contains(strings.Join(e.sf.changed, ","), "qb"), true, "同一個 turn 事件")
			added := false
			for _, ev := range e.sf.events {
				m, ok := ev.payload["message"].(*db.Message)
				added = added || ok && ev.kind == "message_added" && m.Content == orphanedRun
			}
			eq(t, added, true, e.sf.events)
		})
	}
}

func TestAnUnsentMessageIsKeptWhenTheQueueWouldKeepIt(t *testing.T) {
	t.Parallel()
	for name, open := range unsentPaths(func() (queue.Delivered, error) { return notSentYet, nil }, func(t *testing.T, e *orchEnv) {
		exec(t, e.store, runDies)
		e.o.d.Prompts.d.KeepsQueued = func(context.Context, ports.BotID) (string, bool) { return "restarting", true }
	}) {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
			e.refusedInPlace(t, err)
		})
	}
}

func TestEveryRefusalBeforeTypingPutsTheMessageBack(t *testing.T) {
	t.Parallel()
	nothing := func(*testing.T, *orchEnv) {}
	check := func(name, reason string, open func(*testing.T) *orchEnv) {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
			e.refusedInPlace(t, err)
			eq(t, lcBody(t, err)["detail"], any(reason))
			e.sees(t, "resync", "turn_id", "qb")
		})
	}
	for name, open := range unsentPaths(func() (queue.Delivered, error) {
		return queue.Delivered{}, &herdr.HerdrError{Code: "agent_blocked", Message: "no"}
	}, nothing) {
		reason := "pane_send_refused"
		if name == "idle" {
			reason = "agent_blocked"
		}
		check("blocked "+name, reason, open)
	}
	for name, open := range map[string]func(*testing.T) *orchEnv{
		"idle":         idleReplacing,
		"interrupting": func(t *testing.T) *orchEnv { return newReplacing(t).orchEnv },
	} {
		check("attachments "+name, "attachment_binding_failed", func(t *testing.T) *orchEnv {
			e := open(t)
			e.f.bindErr = errors.New("disk I/O error")
			e.o.d.Attach = e.f
			e.f.executeFn = func(context.Context, Client, string) (delivery.Delivered, error) {
				t.Fatal("typed")
				return delivery.Delivered{}, nil
			}
			return e
		})
	}
}

func TestTextLeftInTheComposerIsNeverQueuedAgain(t *testing.T) {
	t.Parallel()
	refused := &herdr.HerdrError{Code: "refused", Message: "no"}
	check := func(name string, open func(*testing.T) *orchEnv) {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			out, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
			if err != nil {
				t.Fatal(err)
			}
			eq(t, out.TurnID+"|"+out.MessageID+"|"+out.Delivery, "qb|mb|unknown")
			eq(t, e.row(t, "qb"), "failed/unknown/"+sameTime)
			eq(t, e.systemNotes(t, "qb"), stop.ReplacedUnknownNote)
			eq(t, e.userQueue(t), "A,C")
			e.noReplacement(t)
			e.sees(t, "resync", "turn_id", "qb")
			if name != "idle" {
				eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id='busy'"), "in_flight")
				eq(t, e.systemNotes(t, "busy"), "")
			}
			_, err = e.o.SendQueuedTurnNow(bg(), "qb", "r")
			eq(t, conflictReason(t, err), turnNotQueued, err)
		})
	}
	for name, open := range unsentPaths(func() (queue.Delivered, error) {
		return queue.Delivered{}, &delivery.TypedError{Err: refused}
	}, func(*testing.T, *orchEnv) {}) {
		check(name, open)
	}
	check("submit key refused", func(t *testing.T) *orchEnv {
		e := newReplacing(t)
		e.sn.keys = []error{refused}
		return e.orchEnv
	})
	check("submit key refused, claude steer", func(t *testing.T) *orchEnv {
		e, svc := newReplacingSteer(t)
		sn := &snScript{typing: queue.Typing{Typed: "typed"}, keys: []error{refused}}
		e.s.d.ClaudeSteer = queue.SendNow{Services: sn, Interruption: svc}
		return e.orchEnv
	})
}

func TestAnotherBotsSteerIsNotTakenForThisReplacement(t *testing.T) {
	t.Parallel()
	e := idleReplacing(t)
	recorded := func() (got bool) {
		if err := e.store.Read(func(q db.CoreConn) (err error) {
			got, err = turnctl.SendNowReplacementRecorded(bg(), q, "qb")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	add := "INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at) VALUES "
	exec(t, e.store, add+"('someone','queued-send-now:qb','x','h','ok','m','t')")
	eq(t, recorded(), false)
	exec(t, e.store, add+"('b','queued-send-now:qb','x','h','ok','m','t')")
	eq(t, recorded(), true)
}

const startWaiters = "UPDATE turns SET awaits_start=1, awaits_idle=0 WHERE status='queued'"

func TestAFollowerOfAStartIsSentNowAndKeepsWaitingForAStartWhenRefused(t *testing.T) {
	t.Parallel()
	for _, runEnds := range []bool{false, true} {
		for name, open := range unsentPaths(func() (queue.Delivered, error) { return notSentYet, nil }, func(t *testing.T, e *orchEnv) {
			if runEnds {
				exec(t, e.store, runDies)
			}
		}) {
			t.Run(name, func(t *testing.T) {
				e := open(t)
				exec(t, e.store, startWaiters)
				_, err := e.o.SendQueuedTurnNow(bg(), "qb", "r")
				e.refusedInPlace(t, err)
				eq(t, scalarString(t, e.store, "SELECT awaits_start || '/' || awaits_idle FROM turns WHERE id='qb'"), "1/0")
				want := "-"
				if runEnds {
					want = "run 已結束（pane exited）"
				}
				eq(t, scalarString(t, e.store, "SELECT IFNULL(start_error,'-') FROM turns WHERE id='qb'"), want)
				eq(t, e.systemNotes(t, "qb"), "")
			})
		}
	}
}

func TestAFollowerOfAStartIsSentNow(t *testing.T) {
	t.Parallel()
	for name, open := range unsentPaths(func() (queue.Delivered, error) { return delivery.Delivered{Kind: delivery.Submitted}, nil }, func(*testing.T, *orchEnv) {}) {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			exec(t, e.store, startWaiters)
			if _, err := e.o.SendQueuedTurnNow(bg(), "qb", "r"); err != nil {
				t.Fatal(err)
			}
			eq(t, e.userQueue(t), "A,C")
		})
	}
}
