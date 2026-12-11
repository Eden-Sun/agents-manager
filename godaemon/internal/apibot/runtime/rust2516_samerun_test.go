package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

var (
	key16    = FullKey{BotID: "b", RunID: "r", TurnID: "t"}
	second16 = FullKey{BotID: "b", RunID: "r", TurnID: "t2"}
)

func (g *rig16) runState() string { return g.text("SELECT state FROM runs WHERE id='r'") }

func TestSameRunStopMissingControlDistinguishesHandover(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	g.putControl(key16, JoinState{kind: joinJoined, completion: CompletionCompleted}, false)
	if _, err := g.rt.CancelAndJoin(context.Background(), second16); !errors.Is(err, stop.APIBusy) {
		t.Fatal("another turn of the same run still holds the control", err)
	}
	g.rt.mu.Lock()
	delete(g.rt.controls, key16)
	g.rt.mu.Unlock()
	if _, err := g.rt.CancelAndJoin(context.Background(), second16); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatal("no control at all is unconfirmed", err)
	}
}

func TestR2OwnerExitPanicShutdownAndIdentityFence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"panic", "shutdown", "aba"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			point := "api_same_run_owner_before_exit"
			if mode == "aba" {
				point = "api_same_run_proof_before_cas"
			}
			entered, release := make(chan struct{}), make(chan struct{})
			g.arm(point, "r", func() {
				close(entered)
				<-release
				if mode == "panic" {
					panic("synthetic owner panic")
				}
			})
			if err := g.rt.Spawn(context.Background(), g.ports(answers("done")), key16); err != nil {
				t.Fatal(err)
			}
			await16(t, entered, point)
			g.rt.mu.Lock()
			rec := g.rt.controls[key16]
			exited := rec.ownerExited
			if mode == "aba" {
				rec.identity = &tag{}
			}
			g.rt.mu.Unlock()
			if exited {
				t.Fatal("the owner has not exited while it is held")
			}
			if mode == "shutdown" {
				g.shutdown()
			}
			close(release)
			if mode == "aba" {
				time.Sleep(60 * time.Millisecond)
			} else {
				g.waitOwnerExit(key16)
			}
			got, _ := g.control(key16)
			if got.ownerExited != (mode != "aba") || got.finalized != nil {
				t.Fatalf("owner_exited=%v finalized=%v", got.ownerExited, got.finalized != nil)
			}
		})
	}
}

func TestR2BotGateBlocksSpawnAndStopUntilRelease(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	p := g.ports(answers("unused"))
	gate, err := g.rt.BotGate(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	spawn := go16(func() error { return g.rt.Spawn(ctx, p, key16) })
	stopping := go16(func() error {
		res, err := g.beginStop(key16, withdrawStop16)
		if err == nil && !res.Applied {
			return errors.New("not applied")
		}
		return err
	})
	pending16(t, spawn, "spawn behind the bot gate")
	pending16(t, stopping, "stop behind the bot gate")
	if g.runState() != "running" {
		t.Fatal("nothing is written while the gate is held")
	}
	cancel()
	if err := result16(t, spawn, "dropped spawn"); err == nil {
		t.Fatal("a dropped spawn admits nothing")
	}
	gate()
	if err := result16(t, stopping, "stop"); err != nil {
		t.Fatal(err)
	}
	if err := g.rt.Spawn(context.Background(), p, key16); err == nil {
		t.Fatal("a stopping run admits no turn")
	}
}

func TestSameRunShutdownPreventsFinalizedProofOnBothOwnerBoundaries(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"api_same_run_owner_before_exit", "api_same_run_proof_before_cas"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			entered, release := g.hold(point, "r")
			if err := g.rt.Spawn(context.Background(), g.ports(answers("done")), key16); err != nil {
				t.Fatal(err)
			}
			await16(t, entered, point)
			g.shutdown()
			release()
			g.waitOwnerExit(key16)
			if rec, ok := g.control(key16); !ok || rec.finalized != nil {
				t.Fatal("shutdown at either owner boundary publishes no proof")
			}
		})
	}
}

func TestSameRunStopCASWinsAfterFirstFinalizedBeforeSecondSpawn(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := answers("first answer")
	p := g.ports(prov)
	var tools atomic.Int32
	p.tools = countingTools{&tools}
	if err := g.rt.Spawn(context.Background(), p, key16); err != nil {
		t.Fatal(err)
	}
	g.waitProof(key16)
	g.addTurn(second16, "c", "fixture second")
	before, _ := g.control(key16)
	cursor, _ := g.rt.SessionCursorOf("b")
	if res, err := g.beginStop(key16, userStop16); err != nil || !res.Applied {
		t.Fatal(res, err)
	}
	if err := g.rt.Spawn(context.Background(), p, second16); err == nil {
		t.Fatal("the stop CAS wins over the second turn")
	}
	if prov.sends.Load() != 1 || tools.Load() != 0 {
		t.Fatal("the refused turn dispatches nothing")
	}
	after, ok := g.control(key16)
	if _, next := g.control(second16); !ok || after.identity != before.identity || after.finalized == nil || next {
		t.Fatal("the first control stays as it was and the second is never installed")
	}
	if cur, _ := g.rt.SessionCursorOf("b"); cur != cursor || g.text("SELECT owner_turn_id FROM api_bot_sessions WHERE bot_id='b'") != "t" {
		t.Fatal("the cursor and the durable owner stay on the first turn")
	}
}

func TestSameRunStopCASFirstBlocksSpawnAndHTTP(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	prov := answers("unused")
	if res, err := g.beginStop(key16, userStop16); err != nil || !res.Applied {
		t.Fatal(res, err)
	}
	if err := g.rt.Spawn(context.Background(), g.ports(prov), key16); err == nil {
		t.Fatal("a stopping run admits no turn")
	}
	if prov.sends.Load() != 0 || g.count("SELECT count(*) FROM api_bot_sessions WHERE bot_id='b'") != 0 {
		t.Fatal("no request and no session")
	}
}

func TestSameRunStopWaitsForRebindHandoverBeforeCAS(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"api_run_spawn_after_owner_writes", "api_same_run_before_control_cas", "api_run_spawn_after_registry"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			p := g.ports(answers("first answer"))
			if err := g.rt.Spawn(context.Background(), p, key16); err != nil {
				t.Fatal(err)
			}
			g.waitTurn("t", "completed")
			g.waitProof(key16)
			g.addTurn(second16, "c", "fixture second")
			reached, release := g.hold(point, "r")
			runnerReached, runnerRelease := g.hold("api_run_runner_before_entry", "r")
			p.provider = &spawnProvider{gate: make(chan struct{})}
			spawn := go16(func() error { return g.rt.Spawn(context.Background(), p, second16) })
			await16(t, reached, point)
			if _, retained := g.control(key16); retained != (point != "api_run_spawn_after_registry") {
				t.Fatal("the old control is replaced only by the registry install", retained)
			}
			stopping := go16(func() error {
				res, err := g.beginStop(key16, userStop16)
				if err == nil && !res.Applied {
					return errors.New("not applied")
				}
				return err
			})
			pending16(t, stopping, "stop during the handover")
			if g.runState() != "running" {
				t.Fatal("the stop CAS waits for the handover")
			}
			release()
			if err := result16(t, spawn, "second spawn"); err != nil {
				t.Fatal(err)
			}
			await16(t, runnerReached, "runner entry")
			if err := result16(t, stopping, "stop"); err != nil {
				t.Fatal(err)
			}
			cancelled := go16(func() error {
				completion, err := g.rt.CancelAndJoin(context.Background(), second16)
				if err == nil && completion != CompletionCancelled {
					return errors.New("not cancelled")
				}
				return err
			})
			pending16(t, cancelled, "cancel before the runner joins")
			g.waitCancelSignal("r")
			runnerRelease()
			if err := result16(t, cancelled, "cancel and join"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
