package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
)

func seedRetirementIntent(e *env, botID, kind, status string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.Write(ctx, func(q db.CoreConn) error {
		id, err := intents.InsertPendingOn(ctx, q, kind, botID, "local", map[string]any{}, 3600)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE intents SET status=? WHERE id=?", status, id)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func retirePromoteRun(pe *passEnv, botID, name string, pane hPane) string {
	pe.t.Helper()
	id := db.NewULID()
	pe.exec("INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,tab_id,agent_name,herdr_session,started_at) VALUES (?,?,'running','idle',?,?,?,?,'test','2026-01-01T00:00:00Z')",
		id, botID, pane.ws, pane.id, pane.tab, name)
	return id
}

func retirePromoteChild(pe *passEnv, parent, name string, pane hPane) (string, string) {
	pe.t.Helper()
	id := pe.bot(name, "claude", "p-local")
	pe.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, id)
	return id, retirePromoteRun(pe, id, agentName("local", parent)+"-"+name, pane)
}

func TestReconcileKeepsChildWithOpenPromote(t *testing.T) {
	for _, path := range []string{"ended_run", "missing_agent", "missing_pane", "parent_replaced"} {
		t.Run(path, func(t *testing.T) {
			pe := newPassEnv(t)
			re := newRetireEnvOn(pe.env)
			pe.pass.deps.Retire = re.c
			writes := 0
			re.c.beforeTx = func(string) { writes++ }
			parent := pe.bot("alfa", "claude", "p-local")
			ws, _ := pe.herdr.workspace()
			pane := pe.herdr.tab(ws)
			kid, run := retirePromoteChild(pe, parent, "kid", pane)
			switch path {
			case "ended_run":
				pe.herdr.closePane(pane.id)
				pe.markExited(run, "pane exited")
			case "missing_pane":
				pe.herdr.closePane(pane.id)
			case "parent_replaced":
				pe.herdr.closePane(pane.id)
				parentPane, successor := pe.herdr.tab(ws), pe.herdr.tab(ws)
				name := agentName("local", parent)
				retirePromoteRun(pe, parent, name, parentPane)
				pe.hints.claim(parent, successor.id)
				pe.herdr.setAgents(agent(name, parentPane, "working"), agent(name+"-opus", successor, "working"))
			}
			status := "running"
			if path == "ended_run" {
				status = "pending"
			}
			seedRetirementIntent(pe.env, kid, "promote", status)

			pe.mustReconcile()
			if re.deleted(kid) || re.records(kid) != 0 || writes != 0 || pe.runOf(kid).State != "exited" {
				t.Fatalf("path=%s deleted=%t retirement writes=%d run=%s", path, re.deleted(kid), writes, pe.runOf(kid).State)
			}
			if path == "parent_replaced" && pe.scalar("SELECT COUNT(*) FROM bots WHERE parent_bot_id=? AND name='opus' AND deleted_at IS NULL", parent) != int64(1) {
				t.Fatal("the replacement should still be adopted")
			}
		})
	}
}

func TestRetireRechecksPromoteBeforeWriting(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(botID string) { seedRetirementIntent(re.env, botID, "promote", "pending") }

	if reason, err := re.c.RetirementBlock(context.Background(), kid); err != nil || reason != nil {
		t.Fatalf("preflight: %v %v", reason, err)
	}
	out := re.retire(kid, whyRunAlreadyEnded, RetireImplicit)
	if out != RetireProtected || re.deleted(kid) || re.records(kid) != 0 || !strings.Contains(re.log.String(), msgRetirePromote) {
		t.Fatalf("out=%s deleted=%t records=%d log=%s", out, re.deleted(kid), re.records(kid), re.log)
	}
}

func TestRetireKeepsChildWhenPromoteCannotBeRead(t *testing.T) {
	t.Run("preflight", func(t *testing.T) {
		pe := newPassEnv(t)
		re := newRetireEnvOn(pe.env)
		pe.pass.deps.Retire = re.c
		parent := pe.bot("alfa", "claude", "p-local")
		ws, _ := pe.herdr.workspace()
		kid, run := retirePromoteChild(pe, parent, "kid", pe.herdr.tab(ws))
		pe.markExited(run, "pane exited")
		pe.exec("INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES(?, 'keep me', 1, ?)", "bot:"+kid, db.Now())
		pe.hide("intents")
		pe.mustReconcile()
		pe.unhide("intents")
		if re.deleted(kid) || re.records(kid) != 0 || pe.defers.count() != 1 ||
			pe.scalar("SELECT COUNT(*) FROM composer_drafts WHERE key=? AND text='keep me'", "bot:"+kid) != int64(1) {
			t.Fatalf("deleted=%t records=%d defers=%d", re.deleted(kid), re.records(kid), pe.defers.count())
		}
	})
	t.Run("transaction", func(t *testing.T) {
		re := newRetireEnv(t)
		kid := re.child()
		re.c.beforeTx = func(string) { re.hide("intents") }
		out := re.retire(kid, whyRunAlreadyEnded, RetireImplicit)
		re.unhide("intents")
		if out != RetireUnreadable || re.deleted(kid) || re.records(kid) != 0 || !strings.Contains(re.log.String(), "read open promote intent") {
			t.Fatalf("out=%s deleted=%t records=%d log=%s", out, re.deleted(kid), re.records(kid), re.log)
		}
	})
}

func TestRetireIgnoresClosedAndUnrelatedPromoteIntents(t *testing.T) {
	for _, state := range []string{"missing", "done", "other_child", "other_kind"} {
		t.Run(state, func(t *testing.T) {
			pe := newPassEnv(t)
			re := newRetireEnvOn(pe.env)
			pe.pass.deps.Retire = re.c
			parent := pe.bot("alfa", "claude", "p-local")
			ws, _ := pe.herdr.workspace()
			kid, run := retirePromoteChild(pe, parent, "kid", pe.herdr.tab(ws))
			pe.markExited(run, "pane exited")
			switch state {
			case "missing":
			case "other_child":
				other := pe.bot("other", "claude", "p-local")
				pe.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, other)
				seedRetirementIntent(pe.env, other, "promote", "pending")
			case "other_kind":
				seedRetirementIntent(pe.env, kid, "delete_bot", "pending")
			default:
				seedRetirementIntent(pe.env, kid, "promote", state)
			}
			pe.mustReconcile()
			if !re.deleted(kid) || re.records(kid) != 1 {
				t.Fatalf("status=%s deleted=%t records=%d", state, re.deleted(kid), re.records(kid))
			}
		})
	}
}

func beginProtectedRetireTest(e *env, childID, runID, newID string) string {
	e.t.Helper()
	ctx := context.Background()
	store := &intents.Store{Core: e.store}
	id, err := store.BeginPromote(ctx, childID, "local", "boot-1", "", map[string]any{"new_id": newID}, 3600)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.Write(ctx, func(q db.CoreConn) error {
		_, err := intents.ProtectPromoteStopOn(ctx, q, childID, runID, id)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestReconcileKeepsStoppedPromoteChildAndDraftAfterTerminalIntent(t *testing.T) {
	for _, state := range []string{"abandoned", "failed"} {
		t.Run(state, func(t *testing.T) {
			pe := newPassEnv(t)
			re := newRetireEnvOn(pe.env)
			pe.pass.deps.Retire = re.c
			writes := 0
			re.c.beforeTx = func(string) { writes++ }
			ws, _ := pe.herdr.workspace()
			pane := pe.herdr.tab(ws)
			kid, run := retirePromoteChild(pe, pe.bot("parent", "claude", "p-local"), "kid", pane)
			id := beginProtectedRetireTest(pe.env, kid, run, "target")
			pe.markExited(run, "pane exited")
			pe.herdr.closePane(pane.id)
			pe.exec("UPDATE intents SET status=? WHERE id=?", state, id)
			pe.exec("INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES(?, 'draft after promote', 1, ?)", "bot:"+kid, db.Now())
			pe.mustReconcile()
			if re.deleted(kid) || re.records(kid) != 0 || writes != 0 ||
				pe.scalar("SELECT COUNT(*) FROM composer_drafts WHERE key=? AND text='draft after promote'", "bot:"+kid) != int64(1) {
				t.Fatalf("reconcile removed the stopped child or draft after %s", state)
			}
		})
	}
}

func TestRetireRechecksDurableProtectAfterTheIntentCloses(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(string) {
		id := beginProtectedRetireTest(re.env, kid, "source", "target")
		re.exec("UPDATE intents SET status='abandoned' WHERE id=?", id)
	}
	out := re.retire(kid, whyRunAlreadyEnded, RetireImplicit)
	if out != RetireProtected || re.deleted(kid) || re.records(kid) != 0 {
		t.Fatalf("promotion inserted after the preflight was ignored: %s", out)
	}
}

func TestStalePromoteCannotRetireAfterProtectionTransfers(t *testing.T) {
	re := newRetireEnv(t)
	kid, target := re.child(), re.bot("target", "claude", "p-local")
	old := beginProtectedRetireTest(re.env, kid, "source", target)
	re.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('target-run',?,'running','idle',?)", target, db.Now())
	if _, err := re.raw.Exec("CREATE TRIGGER reject_stale_retirement BEFORE UPDATE OF deleted_at ON bots BEGIN SELECT RAISE(ABORT,'attempted stale retirement'); END"); err != nil {
		t.Fatal(err)
	}
	re.c.beforeTx = func(string) {
		re.exec("UPDATE intents SET status='abandoned' WHERE id=?", old)
		beginProtectedRetireTest(re.env, kid, "source", target)
	}
	_, err := re.c.RetirePromoted(context.Background(), kid, "promote_recovered", old)
	if !errors.Is(err, intents.ErrPromoteSuperseded) || re.deleted(kid) || re.records(kid) != 0 {
		t.Fatalf("stale completion touched the child: %v", err)
	}
}

func TestPromoteRetirementRequiresAConfirmedTargetRun(t *testing.T) {
	re := newRetireEnv(t)
	kid, target := re.child(), re.bot("target", "claude", "p-local")
	id := beginProtectedRetireTest(re.env, kid, "source", target)
	re.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at) VALUES('target-run',?,'exited','unknown','2000-01-01T00:00:00Z','2000-01-01T00:01:00Z')", target)
	_, err := re.c.RetirePromoted(context.Background(), kid, "promote_recovered", id)
	if err == nil || re.deleted(kid) || re.records(kid) != 0 {
		t.Fatalf("a failed start was enough to retire the child: %v", err)
	}
}

func TestRetireGuardsReadLegacyPromotesEvenBeforeBackfillSucceeds(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.exec("INSERT INTO runs(id,bot_id,state,native_session_id,transcript_path,started_at,ended_at) VALUES('source',?,'stopped','session','/src','2000-01-01T00:00:00Z','2000-01-03T00:00:00Z')", kid)
	re.exec("INSERT INTO intents(id,kind,subject_id,payload_json,status,created_at,updated_at,expires_at) VALUES('legacy','promote',?,'{\"session_id\":\"session\",\"source\":\"/src\"}','failed','2000-01-02T00:00:00Z','2000-01-03T00:00:00Z','2000-01-03T00:00:00Z')", kid)
	reason, err := re.c.RetirementBlock(context.Background(), kid)
	if err != nil || reason == nil || *reason != msgRetirePromote {
		t.Fatalf("pre-backfill guard: %v %v", reason, err)
	}
	if out := re.retire(kid, whyRunAlreadyEnded, RetireImplicit); out != RetireProtected || re.deleted(kid) {
		t.Fatalf("legacy protection did not survive the transactional check: %v", out)
	}
}
