//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type promoteRetirementWorld struct {
	*reconcileWorld
	starts int
}

func (w *promoteRetirementWorld) FinalizeStagedTranscript(context.Context, string, map[string]any, string, string, string, *reconcile.FileIdentity, *reconcile.FileIdentity) error {
	return nil
}

func (w *promoteRetirementWorld) StartPromoted(ctx context.Context, botID string) error {
	w.starts++
	if w.starts == 1 {
		return errors.New("injected start failure")
	}
	return w.c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO runs(id,bot_id,state,started_at) VALUES (?,?,'running',?)", db.NewULID(), botID, db.Now())
		return err
	})
}

func TestPromoteRecoveryExplicitlyRetiresChildAfterRetry(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	src, _ := pr1Seed(t, c, repo, cfgDir)
	const childID = "pr1child"
	const newID = "promote-recovery-target"
	pr1Exec(t, c, "UPDATE runs SET state='exited', ended_at=? WHERE id='pr1run'", db.Now())
	pr1Exec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,'pr1proj','promoted','claude','tok2',?)", newID, db.Now())
	payload := map[string]any{
		"new_id": newID, "name": "promoted", "project_id": "pr1proj", "session_id": pr1SID,
		"source": src, "dest": src + ".staged",
	}
	id, claimed, err := c.run.intents.InsertClaimed(wireCtx, "promote", childID, "local", payload, 3600, "previous-boot")
	if err != nil || !claimed {
		t.Fatalf("seed promote: %t %v", claimed, err)
	}

	world := &promoteRetirementWorld{reconcileWorld: &reconcileWorld{c: c}}
	rec, err := reconcile.NewPromoteRecovery(reconcile.PromoteDeps{
		Store: c.store, Intents: c.run.intentStore, World: world, Locks: c.rt.BotLock, Events: c.bus, BootID: c.state.BootID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rec.Close)
	checkKept := func() {
		t.Helper()
		out, err := c.run.reconcile.retire.Retire(wireCtx, childID, "reconcile_run_already_ended", reconcile.RetireImplicit)
		if err != nil || out != reconcile.RetireProtected {
			t.Fatalf("implicit retirement: %s %v", out, err)
		}
	}
	checkKept()
	if out := rec.DriveOnce(wireCtx, id); !out.Retry() || world.starts != 1 {
		t.Fatalf("first recovery: %v (%s), starts=%d", out, out.Why, world.starts)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE id=? AND status IN ('pending','running')", id); n != 1 {
		t.Fatal("failed start did not leave the intent open")
	}
	checkKept()
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? AND deleted_at IS NULL", childID); n != 1 {
		t.Fatal("failed start did not preserve the child")
	}
	if out := rec.DriveOnce(wireCtx, id); !out.Finished() || world.starts != 2 {
		t.Fatalf("second recovery: %v (%s), starts=%d", out, out.Why, world.starts)
	}
	rec.DriveOnce(wireCtx, id)
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE id=? AND status='done'", id); n != 1 {
		t.Fatal("successful recovery did not complete the promote intent")
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='retire_child' AND subject_id=? AND status='done'", childID); n != 1 {
		t.Fatalf("successful recovery retired the child %d times", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? AND deleted_at IS NOT NULL", childID); n != 1 {
		t.Fatal("successful recovery did not soft-delete the child")
	}
}

func TestHerdrMaintenanceCloseKeepsChildWithOpenPromote(t *testing.T) {
	f := hmNew(t)
	obs := &hmObserve{}
	f.rewire(hmWiring{observe: obs})
	f.mustOpen(10)
	kid, _ := f.kid(hmUserProject, db.Now())
	if _, claimed, err := f.c.run.intents.InsertClaimed(wireCtx, "promote", kid, "local", map[string]any{}, 3600, f.c.state.BootID()); err != nil || !claimed {
		t.Fatalf("seed promote: %t %v", claimed, err)
	}

	w := f.end(f.agm())
	body := hmBody(t, w)
	if w.Code != http.StatusOK || body["closed"] != true {
		t.Fatalf("end = %d %s", w.Code, w.Body)
	}
	if f.deleted(kid) || len(hmRetired(t, body)) != 0 || obs.guardCalls.Load() != 1 || obs.retireCalls.Load() != 0 {
		t.Fatalf("deleted=%t guard calls=%d retire calls=%d", f.deleted(kid), obs.guardCalls.Load(), obs.retireCalls.Load())
	}
}

type promoteRetryDeps struct {
	*pr1LiveDeps
	starts int
}

func (d *promoteRetryDeps) StartResume(ctx context.Context, botID string) (string, error) {
	d.starts++
	if d.starts == 1 {
		return "", errors.New("injected first start failure")
	}
	return d.pr1LiveDeps.StartResume(ctx, botID)
}

func TestPromoteRollbackKeepsTheDraftThroughReconcileAndCanBeResent(t *testing.T) {
	var repo, cfgDir, dataDir string
	opts := shadowOptions(t)
	pr1Options(t, &repo, &cfgDir, &dataDir)(&opts)
	w := l12Build(t, opts)
	w.pane.SetSnapshot(json.RawMessage(`{"panes":[],"workspaces":[]}`))
	c := w.core
	src, _ := pr1Seed(t, c, repo, cfgDir)
	c.hosts.sessions.DefaultConnected.Store(true)
	pr1Exec(t, c, "UPDATE runs SET pane_id='gone-pane' WHERE id='pr1run'")
	pr1Exec(t, c, "INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES('bot:pr1child','draft to preserve',1,?)", db.Now())
	deps := &promoteRetryDeps{pr1LiveDeps: &pr1LiveDeps{Deps: c.hostSvc.promoter.D, c: c, src: src}}
	c.hostSvc.promoter.D = deps

	if _, err := c.hostSvc.promoter.Promote(wireCtx, "pr1child", promote.Request{}); err == nil || deps.starts != 1 {
		t.Fatalf("the first promote did not reach the injected start failure: %v, starts=%d", err, deps.starts)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='promote' AND subject_id='pr1child' AND status='abandoned'"); n != 1 {
		t.Fatalf("abandoned intent count=%d", n)
	}
	if err := c.run.reconcile.runner.ReconcileHost(wireCtx, "local"); err != nil {
		t.Fatal(err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id='pr1child' AND deleted_at IS NULL"); n != 1 {
		t.Fatal("reconcile did not keep the stopped child")
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM composer_drafts WHERE key='bot:pr1child' AND text='draft to preserve'"); n != 1 {
		t.Fatal("reconcile cleared the draft after rollback")
	}
	if _, err := c.hostSvc.promoter.Promote(wireCtx, "pr1child", promote.Request{}); err != nil || deps.starts != 2 || deps.stopCalls != 1 {
		t.Fatalf("resend: %v, starts=%d stops=%d", err, deps.starts, deps.stopCalls)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='retire_child' AND subject_id='pr1child' AND status='done'"); n != 1 {
		t.Fatalf("successful retry retired the child %d times", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM supervisor_notes WHERE supervisor_id='pr1child' AND kind='promote_retirement_protection' AND json_extract(body,'$.intent_id')<>''"); n != 0 {
		t.Fatal("successful retirement left a live protection")
	}
}

func TestFirstPromoteOfStoppedChildKeepsDraftThroughReconcileAndCanBeResent(t *testing.T) {
	var repo, cfgDir, dataDir string
	opts := shadowOptions(t)
	pr1Options(t, &repo, &cfgDir, &dataDir)(&opts)
	w := l12Build(t, opts)
	w.pane.SetSnapshot(json.RawMessage(`{"panes":[],"workspaces":[]}`))
	c := w.core
	pr1Seed(t, c, repo, cfgDir)
	c.hosts.sessions.DefaultConnected.Store(true)
	pr1Exec(t, c, "UPDATE runs SET state='stopped', ended_at='2026-01-02T00:00:00Z', pane_id='gone-pane' WHERE id='pr1run'")
	pr1Exec(t, c, "INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES('bot:pr1child','draft to preserve',1,?)", db.Now())
	deps := &promoteRetryDeps{pr1LiveDeps: &pr1LiveDeps{Deps: c.hostSvc.promoter.D, c: c}}
	c.hostSvc.promoter.D = deps

	if _, err := c.hostSvc.promoter.Promote(wireCtx, "pr1child", promote.Request{}); err == nil || deps.starts != 1 || deps.stopCalls != 0 {
		t.Fatalf("first promote: %v, starts=%d stops=%d", err, deps.starts, deps.stopCalls)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='promote' AND subject_id='pr1child' AND status='abandoned'"); n != 1 {
		t.Fatalf("abandoned intent count=%d", n)
	}
	if err := c.run.reconcile.runner.ReconcileHost(wireCtx, "local"); err != nil {
		t.Fatal(err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id='pr1child' AND deleted_at IS NULL"); n != 1 {
		t.Fatal("reconcile retired the child after its first failed promote")
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM composer_drafts WHERE key='bot:pr1child' AND text='draft to preserve'"); n != 1 {
		t.Fatal("reconcile cleared the draft after the first failed promote")
	}
	if _, err := c.hostSvc.promoter.Promote(wireCtx, "pr1child", promote.Request{}); err != nil || deps.starts != 2 || deps.stopCalls != 0 {
		t.Fatalf("resend: %v, starts=%d stops=%d", err, deps.starts, deps.stopCalls)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='retire_child' AND subject_id='pr1child' AND status='done'"); n != 1 {
		t.Fatalf("successful retry retired the child %d times", n)
	}
}

func TestPromoteLegacyProtectionRunsBeforeTheFirstReconcile(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	src, _ := pr1Seed(t, c, repo, cfgDir)
	pr1Exec(t, c, "UPDATE runs SET state='stopped', ended_at='2026-01-03T00:00:00Z' WHERE id='pr1run'")
	id, claimed, err := c.run.intents.InsertClaimed(wireCtx, "promote", "pr1child", "local", map[string]any{"session_id": pr1SID, "source": src}, 3600, "old-boot")
	if err != nil || !claimed {
		t.Fatalf("seed intent: %t %v", claimed, err)
	}
	pr1Exec(t, c, "UPDATE intents SET status='abandoned', created_at='2026-01-02T00:00:00Z' WHERE id=?", id)
	adopt := slices.IndexFunc(c.recover, func(step step) bool { return step.order == stepAdoptIntents })
	reconcileAt := slices.IndexFunc(c.recover, func(step step) bool { return step.order == stepLocalReconcile })
	if adopt < 0 || reconcileAt < 0 || c.recover[adopt].order >= c.recover[reconcileAt].order {
		t.Fatal("promote backfill must run before the first reconcile")
	}
	if err := c.recover[adopt].run(wireCtx); err != nil {
		t.Fatal(err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM supervisor_notes WHERE kind='promote_retirement_protection' AND json_extract(body,'$.intent_id')=?", id); n != 1 {
		t.Fatal("the stopped legacy promote was not protected by the startup step")
	}
}
