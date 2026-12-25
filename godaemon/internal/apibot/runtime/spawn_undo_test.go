package runtime

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	sessionRow = "SELECT COALESCE((SELECT id||'/'||owner_run_id||'/'||owner_turn_id||'/'||generation||'/'||revision||'/'||checkpoint_json FROM api_bot_sessions),'none')"
	turnRow    = "SELECT status||'|'||delivery||'|'||COALESCE(start_error,'-') FROM turns WHERE id=?"
	refuseUndo = "CREATE TRIGGER fault_undo BEFORE UPDATE ON api_bot_sessions WHEN NEW.revision<OLD.revision BEGIN SELECT RAISE(ABORT,'fixture'); END"
)

func faultDelivery() string {
	return "CREATE TRIGGER fault_delivery BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='ok' BEGIN SELECT RAISE(ABORT,'fixture'); END"
}

type undoRig struct {
	*prod47
	first   string
	session string
	spend   string
}

func newUndoRig(t *testing.T) *undoRig {
	t.Helper()
	g := &undoRig{prod47: newProd47(t)}
	out, err := g.pr.send("api", "fixture", "first")
	if err != nil {
		t.Fatal(err)
	}
	g.completed(out.TurnID)
	g.first, g.session, g.spend = out.TurnID, g.text(sessionRow), g.spent()
	if g.spend == "" || g.spend == "0/0" {
		t.Fatal("the first turn must have recorded spend", g.spend)
	}
	return g
}

func (g *undoRig) spent() string {
	return g.text("SELECT group_concat(state||':'||reserved_microusd||':'||COALESCE(estimated_microusd,'-')) FROM api_bot_attempts")
}

func (g *undoRig) refused(crid string, at string, fn func()) string {
	g.t.Helper()
	turn, err := g.attempt(crid, at, fn)
	if promptRefusal(err) != "api_spawn_failed" && promptRefusal(err) != "api_bot_busy" {
		g.t.Fatal("the prompt must be refused with a reason", err)
	}
	return turn
}

func (g *undoRig) unsettled(crid string, at string, fn func()) string {
	g.t.Helper()
	turn, err := g.attempt(crid, at, fn)
	if !isPromptUnconfirmed(err) {
		g.t.Fatal("a turn that is not settled is not called refused", err)
	}
	return turn
}

func promptRefusal(err error) string {
	if pe, ok := err.(*PromptError); ok && pe.Kind == PromptRefused {
		return pe.Reason
	}
	return ""
}

func (g *undoRig) attempt(crid string, at string, fn func()) (string, error) {
	var turn string
	g.arm("api_native_prompt_after_pending_commit", crid, func() {
		turn = g.text("SELECT id FROM turns WHERE client_request_id=?", crid)
		if fn != nil {
			id := turn
			if at == "api_same_run_before_control_cas" {
				id = "run"
			}
			g.arm(at, id, fn)
		}
	})
	_, err := g.pr.send("api", "fixture", crid)
	return turn, err
}

func (g *undoRig) assertUndone(turn string) {
	g.t.Helper()
	if got := g.text(turnRow, turn); got != "failed|failed|api_spawn_failed" {
		g.t.Fatal("the unstarted turn is settled", got)
	}
	if got := g.text(sessionRow); got != g.session {
		g.t.Fatalf("the session is back at its previous owner:\n%s\n%s", got, g.session)
	}
	if rec, ok := g.control(FullKey{BotID: "api", RunID: "run", TurnID: g.first}); !ok || rec.finalized == nil || g.rt.ControlCount() != 1 {
		g.t.Fatal("the previous control record is back", ok, g.rt.ControlCount())
	}
	if g.spent() != g.spend || len(g.http.Seen()) != 1 {
		g.t.Fatal("nothing is sent and the spend is kept", g.spent(), len(g.http.Seen()))
	}
}

func (g *undoRig) assertPromptable() {
	g.t.Helper()
	out, err := g.pr.send("api", "fixture", "after")
	if err != nil {
		g.t.Fatal("the bot can be prompted again", err)
	}
	g.completed(out.TurnID)
	if len(g.http.Seen()) != 2 || g.count("SELECT count(*) FROM api_bot_attempts") != 2 {
		g.t.Fatal("one request per accepted turn", len(g.http.Seen()))
	}
}

func (g *undoRig) assertStoppable() {
	g.t.Helper()
	if ok, err := g.stopBot("api"); err != nil || !ok {
		g.t.Fatal("the bot can be stopped", ok, err)
	}
	if got := g.text("SELECT state FROM runs WHERE id='run'"); got != "stopped" {
		g.t.Fatal(got)
	}
}

func TestARefusedDeliveryCommitGivesTheRunBackToThePreviousTurn(t *testing.T) {
	t.Parallel()
	for _, prompt := range []bool{true, false} {
		g := newUndoRig(t)
		g.ddl(faultDelivery())
		turn := g.refused("crid", "", nil)
		g.assertUndone(turn)
		if got := g.text("SELECT agent_status FROM runs WHERE id='run'"); got != "idle" {
			t.Fatal("the run is idle again", got)
		}
		g.ddl("DROP TRIGGER fault_delivery")
		if prompt {
			g.assertPromptable()
		}
		g.assertStoppable()
	}
}

func TestARefusedDeliveryCommitOfTheFirstTurnLeavesNoSessionBehind(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	g.ddl(faultDelivery())
	if _, err := g.pr.send("api", "fixture", "crid"); promptRefusal(err) != "api_spawn_failed" {
		t.Fatal(err)
	}
	if g.text(sessionRow) != "none" || g.rt.ControlCount() != 0 || g.count("SELECT count(*) FROM turns WHERE status='failed'") != 1 {
		t.Fatal("the unused session and its control are gone")
	}
	g.ddl("DROP TRIGGER fault_delivery")
	out, err := g.pr.send("api", "fixture", "after")
	if err != nil {
		t.Fatal(err)
	}
	g.completed(out.TurnID)
	if len(g.http.Seen()) != 1 {
		t.Fatal("only the accepted turn is sent", len(g.http.Seen()))
	}
}

func TestAShutdownAfterTheDeliveryCommitLeavesABotThatWorksAfterTheRestart(t *testing.T) {
	t.Parallel()
	g := newUndoRig(t)
	turn := g.refused("crid", "api_native_after_delivery_commit", g.shutdown)
	g.assertUndone(turn)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gate := NewStartupGate()
	boot := &boot16{rt: New(Config{Store: g.store, Shutdown: ctx, Gate: gate}), gate: gate, g: g.rig16}
	if !boot.barrier() {
		t.Fatal("the next boot opens the API gate")
	}
	g.rt = boot.rt
	g.wire()
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('run2','api','running',?)", db.Now())
	out, err := g.pr.send("api", "fixture", "after")
	if err != nil {
		t.Fatal("the bot can be prompted after the restart", err)
	}
	g.waitTurn(out.TurnID, "completed")
	if got := g.text("SELECT owner_run_id||'/'||generation FROM api_bot_sessions"); got != "run2/2" || g.count("SELECT count(*) FROM api_bot_sessions") != 1 {
		t.Fatal("the conversation continues in the same session", got)
	}
	if len(g.http.Seen()) != 2 {
		t.Fatal("the refused turn is never sent", len(g.http.Seen()))
	}
	g.waitOwnerExit(FullKey{BotID: "api", RunID: "run2", TurnID: out.TurnID})
	if ok, err := g.stopBot("api"); err != nil || !ok {
		t.Fatal("the bot can be stopped after the restart", ok, err)
	}
}

func TestAFailedCheckpointSaveOrInstallGivesTheSessionBack(t *testing.T) {
	t.Parallel()
	t.Run("checkpoint save", func(t *testing.T) {
		t.Parallel()
		g := newUndoRig(t)
		g.ddl("CREATE TRIGGER fault_save BEFORE UPDATE OF checkpoint_json ON api_bot_sessions WHEN NEW.owner_turn_id=OLD.owner_turn_id BEGIN SELECT RAISE(ABORT,'fixture'); END")
		turn := g.refused("crid", "", nil)
		g.assertUndone(turn)
		g.ddl("DROP TRIGGER fault_save")
		g.assertPromptable()
		g.assertStoppable()
	})
	t.Run("install", func(t *testing.T) {
		t.Parallel()
		g := newUndoRig(t)
		release := make(chan struct{})
		var ticket *core.RunTicket
		turn := g.refused("crid", "api_same_run_before_control_cas", func() {
			var err error
			ticket, err = g.rt.registry.SpawnTracked(core.RunTurnKey{RunID: "run", TurnID: "other"}, blocking(release, core.TurnCancelled()))
			if err != nil {
				t.Error(err)
			}
		})
		close(release)
		if _, err := ticket.Join(); err != nil {
			t.Fatal(err)
		}
		g.assertUndone(turn)
		g.assertPromptable()
		g.assertStoppable()
	})
}

func TestAnUndoRefusedByTheStoreIsFinishedOnceTheStoreRecovers(t *testing.T) {
	t.Parallel()
	faults := map[string]string{
		"before install": "CREATE TRIGGER fault_save BEFORE UPDATE OF checkpoint_json ON api_bot_sessions WHEN NEW.owner_turn_id=OLD.owner_turn_id BEGIN SELECT RAISE(ABORT,'fixture'); END",
		"after install":  faultDelivery(),
	}
	drops := map[string]string{"before install": "DROP TRIGGER fault_save", "after install": "DROP TRIGGER fault_delivery"}
	for name, fault := range faults {
		for _, stopFirst := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				g := newUndoRig(t)
				g.ddl(fault)
				g.ddl(refuseUndo)
				turn := g.unsettled("crid", "", nil)
				if got := g.text(turnRow, turn); got != "in_flight|pending|-" {
					t.Fatal("the refused undo changes nothing", got)
				}
				if _, err := g.stopBot("api"); err == nil || g.text("SELECT state FROM runs WHERE id='run'") != "running" {
					t.Fatal("a stop waits for the undo instead of stranding the run", err)
				}
				g.ddl(drops[name])
				g.ddl("DROP TRIGGER fault_undo")
				if stopFirst {
					g.assertStoppable()
					if got := g.text(sessionRow); got != g.session || g.spent() != g.spend || len(g.http.Seen()) != 1 {
						t.Fatal("the stop finishes the undo first", got, g.spent())
					}
					return
				}
				g.waitTurn(turn, "failed")
				waitFor(t, "the undo to finish", func() bool {
					g.rt.mu.Lock()
					defer g.rt.mu.Unlock()
					return len(g.rt.undos) == 0
				})
				g.assertUndone(turn)
				g.assertPromptable()
				g.assertStoppable()
			})
		}
	}
}

func TestATurnCancelledWhileTheRunIsStoppingFailsAtOnceAndTheStopFinishes(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"api_native_before_delivery_commit", "api_native_after_delivery_commit"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			g := newUndoRig(t)
			turn := g.refused("crid", at, func() {
				g.exec("UPDATE runs SET state='stopping' WHERE id='run'")
				if at == "api_native_after_delivery_commit" {
					g.shutdown()
				}
			})
			g.assertUndone(turn)
			if got := g.text("SELECT state||'|'||agent_status FROM runs WHERE id='run'"); got != "stopping|working" {
				t.Fatal("a stopping run is not reported idle", got)
			}
			if at == "api_native_before_delivery_commit" {
				g.assertStoppable()
			}
			if len(g.http.Seen()) != 1 {
				t.Fatal(len(g.http.Seen()))
			}
		})
	}
}

func TestAStopBetweenThePromptAndItsSpawnFailsTheTurnAtOnce(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{"stopping": "failed|failed|api_bot_busy", "starting": "in_flight|pending|-"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			g := newUndoRig(t)
			g.arm("api_native_prompt_after_pending_commit", "crid", func() {
				g.exec("UPDATE runs SET state=? WHERE id='run'", state)
			})
			_, err := g.pr.send("api", "fixture", "crid")
			if got := g.text(turnRow, g.text("SELECT id FROM turns WHERE client_request_id='crid'")); got != want {
				t.Fatal(got)
			}
			if state == "starting" {
				if !isPromptUnconfirmed(err) {
					t.Fatal(err)
				}
				return
			}
			if promptRefusal(err) != "api_bot_busy" || len(g.http.Seen()) != 1 {
				t.Fatal(err, len(g.http.Seen()))
			}
			g.assertStoppable()
		})
	}
}

func TestUninstallLeavesALaterControlAlone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	release := make(chan struct{})
	close(release)
	inst := g.install(RunSpec{Key: key, Task: blocking(release, core.TurnCancelled())})
	g.waitFinalized(key)
	later := &controlRecord{identity: &tag{}, joined: newJoinCell(), ownerExited: true}
	g.rt.mu.Lock()
	g.rt.controls[key] = later
	g.rt.mu.Unlock()
	prior := FullKey{BotID: "b", RunID: "r", TurnID: "old"}
	inst.prior, inst.replaced = &prior, &controlRecord{identity: &tag{}, joined: newJoinCell()}
	g.rt.uninstall(inst)
	g.rt.mu.Lock()
	defer g.rt.mu.Unlock()
	if g.rt.controls[key] != later || len(g.rt.controls) != 1 {
		t.Fatal("only the control this spawn installed is replaced")
	}
}
