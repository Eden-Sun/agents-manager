package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type promoteRetirementWorld struct {
	*reconcileWorld
	starts int
}

func (w *promoteRetirementWorld) FinalizeStagedTranscript(context.Context, string, string, string, *reconcile.FileIdentity, *reconcile.FileIdentity) error {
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
