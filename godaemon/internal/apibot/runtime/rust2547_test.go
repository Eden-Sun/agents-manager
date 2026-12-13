package runtime

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type ownerErrPorts struct {
	*dbPorts
	exists bool
}

func (o ownerErrPorts) ExistingSessionOwner(context.Context, string) (string, bool, error) {
	return "", o.exists, errors.New("storage")
}

func TestIdentityForTurnOwnerRunLookupErrorIsUnconfirmedAndExistenceErrorIsUpstream(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		exists bool
		want   error
	}{"owner run lookup": {true, stop.APIUnconfirmed}, "existence": {false, stop.APIUpstream}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			prov := answers("unused")
			err := g.rt.Spawn(context.Background(), ownerErrPorts{g.ports(prov), c.exists}, key16)
			if !errors.Is(err, c.want) || prov.sends.Load() != 0 || g.rt.RegistryActive("r") {
				t.Fatal(err)
			}
		})
	}
}

func TestIdleLifecycleStopCASFirstRejectsSpawnAndHoldsLockThroughCommit(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	g.api()
	prov := answers("unused")
	beforeAdmission, releaseAdmission := g.hold("api_run_stop_before_admission", "r")
	proofDone, releaseCommit := g.hold("api_stop_proof_before_recover", "r")
	stopping := go16(func() error {
		stopped, err := g.stopBot("b")
		if err == nil && !stopped {
			return errors.New("not stopped")
		}
		return err
	})
	await16(t, beforeAdmission, "api_run_stop_before_admission")
	if g.runState() != "stopping" {
		t.Fatal("the stop CAS comes first")
	}
	if err := g.rt.Spawn(context.Background(), g.ports(prov), key16); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatal(err)
	}
	if g.rt.RegistryActive("r") {
		t.Fatal("a CAS-first spawn does not install a registry slot")
	}
	releaseAdmission()
	await16(t, proofDone, "empty registry proof through the real lifecycle stop")
	if g.runState() != "stopping" {
		t.Fatal("the run stays stopping while the proof is paused")
	}
	settler, err := runstate.NewSettler(runstate.SettleDeps{Store: g.store, Locks: g.locks, Clock: portstest.NewFakeClock(1_700_000_000_000), Tasks: appstate.NewBackground(),
		Status: func(context.Context, ports.BotID) {}, Reconcile: func(context.Context, ports.HostID) error { return nil }, Finish: func(context.Context, ports.RunID) {}})
	if err != nil {
		t.Fatal(err)
	}
	settled := make(chan bool, 1)
	go func() {
		settled <- settler.Once(context.Background(), "r", runstate.Settle{Kind: runstate.SettleBackToRunning})
	}()
	select {
	case <-settled:
		t.Fatal("BackToRunning must wait for the bot lock the stop holds")
	case <-time.After(100 * time.Millisecond):
	}
	releaseCommit()
	if err := result16(t, stopping, "lifecycle stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-settled:
		if !ok {
			t.Fatal("the settle finishes once the lock is free")
		}
	case <-time.After(wait16):
		t.Fatal("settle never finished")
	}
	if g.runState() != "stopped" || prov.sends.Load() != 0 {
		t.Fatal(g.runState())
	}
}

func TestCommittedCursorIsPublishedEvenIfStopWinsBeforeCacheUpdate(t *testing.T) {
	t.Parallel()
	d := newDBSettle(t)
	reached := false
	d.owner.Hooks.AfterCommitPrePublish = func(context.Context) {
		reached = true
		if got := d.scalar("SELECT status FROM turns WHERE id='t'"); got != "completed" {
			t.Error("the completion transaction is already committed", got)
		}
		res, err := d.raw.Exec("UPDATE runs SET state='stopping' WHERE id='r' AND state='running'")
		if err != nil {
			t.Error(err)
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Error("the stop wins before the cache update")
		}
	}
	d.settle()
	cur, ok := d.rt.SessionCursorOf("b")
	if !reached || !ok || cur.Identity != d.id {
		t.Fatalf("%v %+v %v", reached, cur, ok)
	}
	if got := d.scalar("SELECT revision FROM api_bot_sessions WHERE id='s'"); got != strconv.FormatInt(cur.Revision, 10) {
		t.Fatal(got, cur.Revision)
	}
}

func TestLifecycleStopJoinsALiveRunnerAfterItsTurnRowIsTerminal(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	tools := newBlockingTools()
	p, prov := g.toolPorts(tools)
	if err := g.rt.Spawn(context.Background(), p, key16); err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	await16(t, tools.entered, "the tool gate")
	g.exec("UPDATE turns SET status='completed',completed_at=? WHERE id='t'", db.Now())
	stopping := go16(func() error {
		stopped, err := g.stopBot("b")
		if err == nil && !stopped {
			return errors.New("not stopped")
		}
		return err
	})
	waitFor(t, "stopping", func() bool { return g.runState() == "stopping" })
	waitFor(t, "the run-scoped proof requests cancellation", tools.cancelled)
	if !g.rt.Live(context.Background(), key16) {
		t.Fatal("the runner is live while the tool is held")
	}
	pending16(t, stopping, "stop before the tracked runner joins")
	close(tools.release)
	if err := result16(t, stopping, "lifecycle stop"); err != nil {
		t.Fatal(err)
	}
	if g.rt.Live(context.Background(), key16) {
		t.Fatal("stop returns only after the tracked runner is joined")
	}
	if g.runState() != "stopped" || g.text("SELECT status FROM turns WHERE id='t'") != "completed" {
		t.Fatal("an idle proof does not rewrite a terminal turn")
	}
}

func TestLifecycleStopWaitsForTheRealToolJoinBeforeSettling(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	tools := newBlockingTools()
	p, prov := g.toolPorts(tools)
	if err := g.rt.Spawn(context.Background(), p, key16); err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	await16(t, tools.entered, "the tool gate")
	stopping := go16(func() error {
		stopped, err := g.stopBot("b")
		if err == nil && !stopped {
			return errors.New("not stopped")
		}
		return err
	})
	waitFor(t, "cancellation reaches the runner before stop returns", tools.cancelled)
	pending16(t, stopping, "lifecycle stop before the tool runner joins")
	if !g.rt.Live(context.Background(), key16) {
		t.Fatal("the blocked task has not joined")
	}
	if g.runState() != "stopping" || g.text("SELECT status FROM turns WHERE id='t'") != "in_flight" {
		t.Fatal("nothing is settled before the join", g.runState())
	}
	close(tools.release)
	if err := result16(t, stopping, "lifecycle stop"); err != nil {
		t.Fatal(err)
	}
	if g.rt.Live(context.Background(), key16) {
		t.Fatal("the runner stays live after the true join")
	}
	if g.runState() != "stopped" || g.text("SELECT status FROM turns WHERE id='t'") != "failed" || prov.sends.Load() != 1 {
		t.Fatal(g.runState(), g.text("SELECT status FROM turns WHERE id='t'"), prov.sends.Load())
	}
}

func TestNativeFreshDescriptorGateTimeoutIsBotScopedAndQuarantineClosed(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seed16)
	g.addBot("b2", "r2", "t2", "c2", "fixture")
	for _, bot := range []string{"b", "b2"} {
		run, turn := "r", "t"
		if bot == "b2" {
			run, turn = "r2", "t2"
		}
		g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES(?,?,?,?,1,0,'{}',?,?,?)",
			"s-"+bot, bot, run, turn, db.Now(), db.Now(), db.IsoIn(3600))
	}
	release, err := g.rt.BotGate(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan FreshAvailability, 1)
	go func() {
		got, _ := g.native.FreshTarget(context.Background(), "b")
		waiting <- got
	}()
	other, target := g.native.FreshTarget(context.Background(), "b2")
	if other != FreshAvailable || target.SessionID != "s-b2" || target.Generation != 1 {
		t.Fatal(other, target)
	}
	select {
	case got := <-waiting:
		if got != FreshUnavailable {
			t.Fatal("a held bot gate times out as unavailable", got)
		}
	case <-time.After(wait16):
		t.Fatal("the bot gate wait is bounded")
	}
	release()
	g.rt.mu.Lock()
	g.rt.quarantine["b"] = &tag{}
	g.rt.mu.Unlock()
	if got, _ := g.native.FreshTarget(context.Background(), "b"); got != FreshUnavailable {
		t.Fatal("a quarantined bot is unavailable", got)
	}
	if g.count("SELECT count(*) FROM api_bot_sessions WHERE bot_id IN ('b','b2')") != 2 {
		t.Fatal("reading the descriptor deletes nothing")
	}
}

func TestNativePromptRefusesBadAttachmentsBeforeAnyTurnAndBindsGoodOnes(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("api", false)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('run','api','running',?)", db.Now())
	g.exec("UPDATE bots SET effort='high' WHERE id='api'")
	prov := answers("answer")
	pr := g.prompter(g.ports(prov))
	pr.attach.items = map[string]PromptAttachment{
		"gif":   {ID: "gif", Name: "a.gif", MIME: "image/gif", Size: 10, Path: "/fixture/a.gif"},
		"text":  {ID: "text", MIME: "text/plain", Size: 10},
		"big":   {ID: "big", MIME: "application/pdf", Size: maxPromptAttachmentBytes + 1},
		"half":  {ID: "half", MIME: "image/png", Size: maxPromptAttachmentBytes/2 + 1},
		"half2": {ID: "half2", MIME: "image/webp", Size: maxPromptAttachmentBytes/2 + 1},
	}
	for name, c := range map[string]struct {
		ids    []string
		reason string
	}{"unknown": {[]string{"missing"}, "unknown attachment"}, "format": {[]string{"text"}, "unsupported attachment format"},
		"one too large": {[]string{"big"}, "attachment too large"}, "sum too large": {[]string{"half", "half2"}, "attachment too large"}} {
		_, err := pr.Prompt(context.Background(), "api", "fixture", "crid-"+name, 300, c.ids, nil)
		var pe *PromptError
		if !errors.As(err, &pe) || pe.Kind != PromptRefused || pe.Reason != c.reason {
			t.Fatal(name, err)
		}
	}
	if g.count("SELECT count(*) FROM turns") != 0 || prov.sends.Load() != 0 {
		t.Fatal("a refused attachment leaves no turn")
	}
	if _, err := pr.send("api", "  ", "crid"); !errors.Is(err, errPromptUnconfirmed) {
		t.Fatal("blank text is unconfirmed", err)
	}
	out, err := pr.Prompt(context.Background(), "api", "fixture", "crid", 3600, []string{"gif"}, nil)
	if err != nil || pr.attach.bound.Load() != 1 || pr.published.Load() != 1 {
		t.Fatal(out, err)
	}
	if got := pr.attach.bindings(); len(got) != 1 || got[0] != pr.attach.items["gif"] {
		t.Fatal("the binding receives the resolved attachment, not only its id", got)
	}
	if got := g.text("SELECT cache_ttl_secs FROM turns WHERE id=?", out.TurnID); got != "3600" {
		t.Fatal("only 3600 is kept, anything else becomes 300", got)
	}
	g.waitSends(prov, 1)
	waitFor(t, "the runner to exit", func() bool {
		return !g.rt.Live(context.Background(), FullKey{BotID: "api", RunID: "run", TurnID: out.TurnID})
	})
}

func (g *rig16) promptSeed() {
	g.apiBotRow("api", false)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('run','api','running',?)", db.Now())
	g.exec("UPDATE bots SET effort='high' WHERE id='api'")
}

func (g *rig16) assertNothingAccepted(pr *prompter16, prov *spawnProvider) {
	g.t.Helper()
	for _, table := range []string{"turns", "messages", "conversations"} {
		if n := g.count("SELECT count(*) FROM " + table); n != 0 {
			g.t.Fatal("a refused prompt leaves no row in", table, n)
		}
	}
	if prov.sends.Load() != 0 || pr.published.Load() != 0 || g.rt.ControlCount() != 0 {
		g.t.Fatal("a refused prompt never dispatches", prov.sends.Load(), pr.published.Load(), g.rt.ControlCount())
	}
}

func TestNativePromptOfAnExplicitlyRetiringBotWritesAndDispatchesNothing(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	prov := answers("unused")
	pr := g.prompter(g.ports(prov))
	g.rt.mu.Lock()
	g.rt.quarantine["api"] = &tag{}
	g.rt.mu.Unlock()
	if _, err := pr.send("api", "fixture", "crid"); !errors.Is(err, errPromptUnconfirmed) {
		t.Fatal(err)
	}
	g.assertNothingAccepted(pr, prov)
}

func TestNativePromptBindingFailureRollsBackTheTurnAndMessage(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	prov := answers("unused")
	pr := g.prompter(g.ports(prov))
	pr.attach.items = map[string]PromptAttachment{"a1": {ID: "a1", Name: "a1.png", MIME: "image/png", Size: 10, Path: "/fixture/a1.png"}}
	pr.attach.bindErr = errors.New("attachment is no longer ready")
	if _, err := pr.Prompt(context.Background(), "api", "fixture", "crid", 300, []string{"a1"}, nil); !errors.Is(err, errPromptUnconfirmed) {
		t.Fatal(err)
	}
	if pr.attach.bound.Load() != 1 {
		t.Fatal("the binding ran inside the transaction")
	}
	g.assertNothingAccepted(pr, prov)
}

func TestNativePromptShutdownBeforeCommitRollsBackAndNeverDispatches(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	prov := answers("unused")
	pr := g.prompter(g.ports(prov))
	pr.attach.items = map[string]PromptAttachment{"a1": {ID: "a1", Name: "a1.png", MIME: "image/png", Size: 10, Path: "/fixture/a1.png"}}
	pr.attach.onBind = g.shutdown
	if _, err := pr.Prompt(context.Background(), "api", "fixture", "crid", 300, []string{"a1"}, nil); !errors.Is(err, errPromptUnconfirmed) {
		t.Fatal(err)
	}
	if !g.rt.ShuttingDown() {
		t.Fatal("the fixture shut the runtime down mid-transaction")
	}
	g.assertNothingAccepted(pr, prov)
}

func TestNewPrompterRefusesAnyMissingDependency(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	pr := g.prompter(g.ports(answers("unused")))
	full := pr.d
	for name, strip := range map[string]func(*PromptDeps){
		"maintenance": func(d *PromptDeps) { d.Maintenance = nil },
		"attachments": func(d *PromptDeps) { d.Attachments = nil },
		"compose":     func(d *PromptDeps) { d.Compose = nil },
		"spawner":     func(d *PromptDeps) { d.Spawner = nil },
		"publish":     func(d *PromptDeps) { d.Publish = nil },
	} {
		d := full
		strip(&d)
		if _, err := NewPrompter(pr.n, d); !errors.Is(err, ErrPrompterNotReady) {
			t.Fatal(name, err)
		}
	}
	if _, err := NewPrompter(nil, full); !errors.Is(err, ErrPrompterNotReady) {
		t.Fatal("a prompter needs its native runtime", err)
	}
}

func TestNewPrompterRefusesATypedNilPort(t *testing.T) {
	t.Parallel()
	for name, strip := range map[string]func(*PromptDeps){
		"production spawner": func(d *PromptDeps) { var prod *Production; d.Spawner = prod },
		"maintenance":        func(d *PromptDeps) { d.Maintenance = (*window16)(nil) },
		"attachments":        func(d *PromptDeps) { d.Attachments = (*attachments16)(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seedNoAPI16)
			g.promptSeed()
			prov := answers("unused")
			pr := g.prompter(g.ports(prov))
			d := pr.d
			strip(&d)
			before := g.count("SELECT count(*) FROM turns")
			got, err := NewPrompter(pr.n, d)
			if !errors.Is(err, ErrPrompterNotReady) || got != nil {
				t.Fatal("a typed nil port is a missing dependency", got, err)
			}
			if g.count("SELECT count(*) FROM turns") != before || g.count("SELECT count(*) FROM turns WHERE delivery='pending'") != 0 || prov.sends.Load() != 0 {
				t.Fatal("a refused prompter leaves no pending turn")
			}
		})
	}
}

func TestNativePromptNeverCreatesATurnForARelayRequestThatIsNoLongerPending(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	g.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,error) VALUES('rq','cli','api','k','fixture','[]','failed',?,'api_cap_settings_unreadable')", db.Now())
	prov := answers("answer")
	pr := g.prompter(g.ports(prov))
	if _, err := pr.send("api", "fixture", "relay-request:rq"); !errors.Is(err, errPromptUnconfirmed) {
		t.Fatal(err)
	}
	g.assertNothingAccepted(pr, prov)
	g.exec("UPDATE relay_requests SET state='pending',error=NULL WHERE id='rq'")
	out, err := pr.send("api", "fixture", "relay-request:rq")
	if err != nil || out.TurnID == "" {
		t.Fatal(out, err)
	}
	g.waitSends(prov, 1)
	waitFor(t, "the runner to exit", func() bool {
		return !g.rt.Live(context.Background(), FullKey{BotID: "api", RunID: "run", TurnID: out.TurnID})
	})
}
