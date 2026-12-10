package runtime

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

func TestRetentionScanSQLMatchesTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"../../../../daemon/src/api_bot/retention.rs", "../../../../daemon/src/api_bot/startup_gate.rs"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for _, part := range strings.Split(sqlHasAPIBots, kinds.APISQLList) {
			if !strings.Contains(src, "\""+part) && !strings.Contains(src, part+"\"") {
				t.Errorf("%s drifted: sqlHasAPIBots", file)
			}
		}
		if !strings.Contains(src, "api_kinds_sql!()") {
			t.Errorf("%s no longer splices the API kinds", file)
		}
	}
}

func (g *rig16) expiredOldSession() {
	now := db.Now()
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('old-run','b','exited',?)", now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('old-turn','c','old-run','web','failed','ok',?)", now)
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('old-session','b','old-run','old-turn',1,1,'{}',?,?,?)", now, now, db.IsoIn(-60))
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('old-session','b','old-run','old-turn',1,1,'failed','applied',?,?)", now, now)
}

func applied(g *rig16, mode stop.APIBeginStopMode) error {
	res, err := g.beginStop(key16, mode)
	if err == nil && !res.Applied {
		return errors.New("not applied")
	}
	return err
}

func TestRetentionScanRetiresAProvenExpiredSessionAndDefersTheRest(t *testing.T) {
	t.Parallel()
	g := newRig16(t, nativeSeed)
	g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('no-owner','p','no-owner','claude-api','fake',?)", db.Now())
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('no-owner-session','no-owner',1,1,'{}',?,?,?)", db.Now(), db.Now(), db.IsoIn(-60))
	if err := g.scan(); err != nil {
		t.Fatal(err)
	}
	if g.sessions("r2-session") != 0 || g.sessions("no-owner-session") != 1 {
		t.Fatal("a proven expired session goes; one without an owner run is deferred")
	}
	g.gate.state.Store(gatePending)
	g.exec("UPDATE api_bot_sessions SET owner_run_id='r2-run' WHERE id='no-owner-session'")
	if err := g.scan(); err != nil || g.sessions("no-owner-session") != 1 {
		t.Fatal("a closed startup gate never scans", err)
	}
}

func TestR2ScannerSerializesCrossRunSpawnAndStop(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"spawn", "stop", "idle", "cancel", "proof"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			if operation == "idle" || operation == "proof" {
				state := "running"
				if operation == "proof" {
					state = "stopping"
				}
				g.exec("UPDATE turns SET status='failed' WHERE id='t'")
				g.exec("UPDATE runs SET agent_status='idle',state=? WHERE id='r'", state)
			}
			g.expiredOldSession()
			prov := answers("answer")
			entered, release := g.hold("api_retention_before_tx", "old-run")
			scan := go16(g.scan)
			await16(t, entered, "api_retention_before_tx")
			var op <-chan error
			switch operation {
			case "spawn":
				op = go16(func() error { _ = g.rt.Spawn(context.Background(), g.ports(prov), key16); return nil })
			case "cancel":
				op = go16(func() error {
					if _, err := g.rt.CancelAndJoin(context.Background(), key16); !errors.Is(err, stop.APIUnconfirmed) {
						return errors.New("cancel without a control must be unconfirmed")
					}
					return nil
				})
			case "proof":
				op = go16(func() error {
					_, err := g.rt.StopProof(context.Background(), RunKey{BotID: "b", RunID: "r"})
					return err
				})
			case "idle":
				op = go16(func() error { return applied(g, stop.APIBeginStopMode{Idle: true}) })
			default:
				op = go16(func() error { return applied(g, withdrawStop16) })
			}
			pending16(t, op, operation+" behind the scanner")
			if prov.sends.Load() != 0 {
				t.Fatal("nothing is dispatched while the scanner holds the gates")
			}
			release()
			if err := result16(t, scan, "scan"); err != nil {
				t.Fatal(err)
			}
			if err := result16(t, op, operation); err != nil {
				t.Fatal(err)
			}
			if g.sessions("old-session") != 1 {
				t.Fatal("an active successor must prevent retention")
			}
		})
	}
}

func TestR2StopTransactionBlocksActualScannerUntilCommit(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.expiredOldSession()
	g.api()
	entered, release := make(chan struct{}), make(chan struct{})
	g.beginTx = func(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error) {
		close(entered)
		<-release
		return g.stop.APIBeginStopTransaction(ctx, key, mode, shutdown)
	}
	stopping := go16(func() error { return applied(g, withdrawStop16) })
	await16(t, entered, "stop transaction")
	scan := go16(g.scan)
	waitFor(t, "scanner lifecycle lock", func() bool { return g.lifecycleLockHeld("b") })
	pending16(t, scan, "scanner behind the stop's bot gate")
	close(release)
	if err := result16(t, stopping, "stop"); err != nil {
		t.Fatal(err)
	}
	if err := result16(t, scan, "scan"); err != nil {
		t.Fatal(err)
	}
	if g.sessions("old-session") != 1 {
		t.Fatal("a stopping run keeps its bot's session")
	}
}

func TestR2SpawnHoldsBotGateUntilRunnerIsInstalled(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := answers("answer")
	entered, release := g.hold("api_run_spawn_after_owner_writes", "r")
	spawn := go16(func() error { return g.rt.Spawn(context.Background(), g.ports(prov), key16) })
	await16(t, entered, "api_run_spawn_after_owner_writes")
	g.exec("UPDATE api_bot_sessions SET expires_at=? WHERE bot_id='b'", db.IsoIn(-60))
	scan := go16(g.scan)
	waitFor(t, "scanner lifecycle lock", func() bool { return g.lifecycleLockHeld("b") })
	pending16(t, scan, "scanner behind the spawn's bot gate")
	if prov.sends.Load() != 0 {
		t.Fatal("the runner is not installed yet")
	}
	release()
	if err := result16(t, spawn, "spawn"); err != nil {
		t.Fatal(err)
	}
	if err := result16(t, scan, "scan"); err != nil {
		t.Fatal(err)
	}
	if g.count("SELECT count(*) FROM api_bot_sessions WHERE bot_id='b'") != 1 {
		t.Fatal("the live owner's session survives the scan")
	}
}

func TestR2CancelTrueJoinAllowsScannerToObserveLiveOwner(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	entered, release := g.hold("api_run_runner_before_entry", "r")
	if err := g.rt.Spawn(context.Background(), g.ports(&spawnProvider{gate: make(chan struct{})}), key16); err != nil {
		t.Fatal(err)
	}
	await16(t, entered, "runner entry")
	g.exec("UPDATE api_bot_sessions SET expires_at=? WHERE bot_id='b'", db.IsoIn(-60))
	if err := applied(g, withdrawStop16); err != nil {
		t.Fatal(err)
	}
	cancelled := go16(func() error {
		completion, err := g.rt.CancelAndJoin(context.Background(), key16)
		if err == nil && completion != CompletionCancelled {
			return errors.New("not cancelled")
		}
		return err
	})
	pending16(t, cancelled, "cancel before the runner joins")
	if err := g.scan(); err != nil {
		t.Fatal(err)
	}
	if g.count("SELECT count(*) FROM api_bot_sessions WHERE bot_id='b'") != 1 {
		t.Fatal("the scanner sees the live owner and keeps the session")
	}
	release()
	if err := result16(t, cancelled, "cancel and join"); err != nil {
		t.Fatal(err)
	}
}
