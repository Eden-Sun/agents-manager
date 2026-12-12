package runtime

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	sqlValidatedTurn16    = "SELECT t.prompt_text FROM bots b JOIN projects p ON p.id=b.project_id JOIN runs r ON r.bot_id=b.id JOIN turns t ON t.run_id=r.id WHERE b.id=? AND b.deleted_at IS NULL AND b.kind IN " + kinds.APISQLList + " AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND r.id=? AND r.state='running' AND t.id=? AND t.status='in_flight'"
	sqlSameConversation16 = "SELECT EXISTS(SELECT 1 FROM turns old JOIN turns next ON next.conversation_id=old.conversation_id WHERE old.id=? AND old.run_id=? AND next.id=? AND next.run_id=? AND next.status='in_flight' AND (next.delivery='ok' OR (? AND next.delivery='pending')))"
	sqlSessionExists16    = "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL)"
	sqlSessionOwner16     = "SELECT owner_run_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL"

	seed16 = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,effort,fast,hook_token,created_at) VALUES('b','p','bot','claude-api','high',0,'fixture','2026-01-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r','b','running','2026-01-01T00:00:00.000Z');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES('t','c','r','web','in_flight','ok','fixture','2026-01-01T00:00:00.000Z');
`
	wait16 = 10 * time.Second
)

var (
	tpl16Once sync.Once
	tpl16     []byte
	tpl16Err  error
)

func buildTemplate16(t *testing.T) ([]byte, error) {
	live, _ := testdb.Fresh(t, "")
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func cloneStore16(t *testing.T, seedSQL string) (*db.CoreStore, *sql.DB) {
	t.Helper()
	tpl16Once.Do(func() { tpl16, tpl16Err = buildTemplate16(t) })
	if tpl16Err != nil {
		t.Fatal(tpl16Err)
	}
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	if err := errors.Join(os.WriteFile(path, tpl16, 0o600), os.WriteFile(db.Path(live), tpl16, 0o600)); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(seedSQL); err != nil {
		t.Fatal(err)
	}
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		raw.Close()
		shadow.Close()
	})
	return store, raw
}

type rig16 struct {
	*nativeRig
	ctx     context.Context
	gate    *StartupGate
	stop    *stop.Service
	beginTx BeginStopFunc
}

func newRig16(t *testing.T, seedSQL string) *rig16 {
	t.Helper()
	store, raw := cloneStore16(t, seedSQL)
	ctx, cancel := context.WithCancel(context.Background())
	gate := NewStartupGate()
	gate.state.Store(gateReady)
	nr := &nativeRig{raw: raw, locks: appstate.NewBotLocks(), pre: &fakePreflight{limits: StartLimits{MaxOutputTokens: 8192, MaxTurnCostMicrousd: 5_000_000}, sandbox: true}}
	nr.rig = &rig{t: t, store: store, shutdown: cancel}
	nr.rt = New(Config{Store: store, Shutdown: ctx, Gate: gate, ShutdownJoinTimeout: wait16, Race: func(point, id string) {
		if fn, ok := nr.races.LoadAndDelete(point + "|" + id); ok {
			fn.(func())()
		}
	}})
	nr.stopper = &fakeStopper{store: store}
	native, err := NewNative(NativeDeps{Runtime: nr.rt, Store: store, Locks: nr.locks, Stopper: nr.stopper, Preflight: nr.pre, Hooks: NativeHooks{
		RetireLostAck: func(session string) bool {
			_, ok := nr.lostAck.LoadAndDelete(session)
			return ok
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	nr.native = native
	g := &rig16{nativeRig: nr, ctx: ctx, gate: gate}
	t.Cleanup(func() {
		nr.races.Range(func(k, _ any) bool {
			nr.races.Delete(k)
			return true
		})
		cancel()
		native.Close()
		g.drain()
	})
	return g
}

func (g *rig16) drain() {
	deadline := time.Now().Add(wait16)
	for time.Now().Before(deadline) {
		g.rt.mu.Lock()
		busy := false
		for k, rec := range g.rt.controls {
			if !rec.ownerExited || g.rt.registry.IsActive(k.RunID) {
				busy = true
			}
		}
		g.rt.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (g *rig16) hold(point, id string) (<-chan struct{}, func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	g.races.Store(point+"|"+id, func() {
		close(entered)
		<-release
	})
	return entered, sync.OnceFunc(func() { close(release) })
}

func (g *rig16) arm(point, id string, fn func()) { g.races.Store(point+"|"+id, fn) }

func await16(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(wait16):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func result16[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(wait16):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

func pending16[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s must still be waiting", what)
	case <-time.After(40 * time.Millisecond):
	}
}

func go16[T any](fn func() T) <-chan T {
	out := make(chan T, 1)
	go func() { out <- fn() }()
	return out
}

func (g *rig16) control(k FullKey) (controlRecord, bool) {
	g.rt.mu.Lock()
	defer g.rt.mu.Unlock()
	rec, ok := g.rt.controls[k]
	if !ok {
		return controlRecord{}, false
	}
	return *rec, true
}

func (g *rig16) putControl(k FullKey, state JoinState, ownerExited bool) {
	cell := newJoinCell()
	cell.state = state
	g.rt.mu.Lock()
	g.rt.controls[k] = &controlRecord{identity: &tag{}, cancel: func() {}, joined: cell, ownerExited: ownerExited}
	g.rt.mu.Unlock()
}

func (g *rig16) waitProof(k FullKey) {
	g.t.Helper()
	waitFor(g.t, "finalized proof", func() bool {
		rec, ok := g.control(k)
		return ok && rec.finalized != nil
	})
}

func (g *rig16) waitCancelSignal(run string) {
	g.t.Helper()
	waitFor(g.t, "runner cancel signal", func() bool { return g.rt.registry.CancelSignalled(run) })
}

func (g *rig16) waitOwnerExit(k FullKey) {
	g.t.Helper()
	waitFor(g.t, "owner exit", func() bool {
		rec, ok := g.control(k)
		return ok && rec.ownerExited
	})
}

func (g *rig16) waitTurn(turn, status string) {
	g.t.Helper()
	waitFor(g.t, "turn "+status, func() bool {
		return g.count("SELECT count(*) FROM turns WHERE id=? AND status=?", turn, status) == 1
	})
}

func (g *rig16) text(query string, args ...any) string {
	g.t.Helper()
	var v sql.NullString
	if err := g.raw.QueryRow(query, args...).Scan(&v); err != nil {
		g.t.Fatal(err)
	}
	return v.String
}

func (g *rig16) addBot(bot, run, turn, conv, prompt string) FullKey {
	now := db.Now()
	g.exec("INSERT OR IGNORE INTO bots(id,project_id,name,kind,effort,fast,hook_token,created_at) VALUES(?,'p',?,'claude-api','high',0,'fixture',?)", bot, "api-test-"+bot, now)
	g.exec("INSERT OR IGNORE INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", conv, bot, now)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,'running',?)", run, bot, now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES(?,?,?,'web','in_flight','ok',?,?)", turn, conv, run, prompt, now)
	return FullKey{BotID: bot, RunID: run, TurnID: turn}
}

func (g *rig16) addTurn(k FullKey, conv, prompt string) {
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES(?,?,?,'web','in_flight','ok',?,?)", k.TurnID, conv, k.RunID, prompt, db.Now())
}

type countingTools struct{ calls *atomic.Int32 }

func (c countingTools) Execute(context.Context, core.ToolCall) (string, bool) {
	c.calls.Add(1)
	return "ok", true
}

type dbPorts struct {
	*spawnPorts
	store    *db.CoreStore
	tools    runner.Tools
	override core.Provider
}

func (g *rig16) ports(p *spawnProvider) *dbPorts {
	return &dbPorts{spawnPorts: newSpawnPorts(g.rig, p), store: g.store}
}

func answers(texts ...string) *spawnProvider {
	p := &spawnProvider{}
	for _, text := range texts {
		p.replies = append(p.replies, answer(text))
	}
	return p
}

func (d *dbPorts) Plan(ctx context.Context, key FullKey, native bool) (TurnPlan, error) {
	var prompt sql.NullString
	found := false
	err := d.store.Read(func(q db.CoreConn) error {
		var err error
		found, err = scanRow(ctx, q, sqlValidatedTurn16, []any{key.BotID, key.RunID, key.TurnID}, &prompt)
		return err
	})
	if err != nil {
		return TurnPlan{}, stop.APIUpstream
	}
	if !found || !trimmedNonEmpty(prompt.String) {
		return TurnPlan{}, stop.APIIdentityMismatch
	}
	plan, err := d.spawnPorts.Plan(ctx, key, native)
	plan.Prompt = prompt.String
	if d.tools != nil {
		plan.Tools = d.tools
	}
	if d.override != nil {
		plan.NewProvider = func() (core.Provider, error) { return d.override, nil }
	}
	return plan, err
}

func (d *dbPorts) VerifyProof(ctx context.Context, proof *Finalized) bool {
	probe, err := runner.ProbeAfterJoin(ctx, d.store, proof.Identity, proof.Payload)
	return err == nil && probe.Kind == runner.ProbeApplied && probe.Committed != nil && probe.Committed.SessionRevision == proof.Revision
}

func (d *dbPorts) SameConversation(ctx context.Context, priorTurn string, key FullKey, native bool) (bool, error) {
	return scalarExists(ctx, d.store, sqlSameConversation16, priorTurn, key.RunID, key.TurnID, key.RunID, native)
}

func (d *dbPorts) ExistingSessionOwner(ctx context.Context, bot string) (string, bool, error) {
	exists, err := scalarExists(ctx, d.store, sqlSessionExists16, bot)
	if err != nil || !exists {
		return "", false, err
	}
	var owner sql.NullString
	err = d.store.Read(func(q db.CoreConn) error {
		_, err := scanRow(ctx, q, sqlSessionOwner16, []any{bot}, &owner)
		return err
	})
	return owner.String, true, err
}

func (d *dbPorts) ProveNativeResume(ctx context.Context, bot, run, old string) (SessionCursor, error) {
	return ProveNativeResume(ctx, d.store, bot, run, old)
}

type stopWorld16 struct{}

func (stopWorld16) EmitTurn(context.Context, ports.TurnID)                      {}
func (stopWorld16) EmitMessageAdded(context.Context, ports.BotID, db.Message)   {}
func (stopWorld16) BotStatusChanged(context.Context, ports.BotID) error         { return nil }
func (stopWorld16) AnnounceRevoked(context.Context, ports.TurnID, stop.Revoked) {}
func (stopWorld16) RefuseHandedOff(context.Context, ports.BotID) error          { return nil }
func (stopWorld16) RefreshBackgroundJobs(context.Context, db.Run, string) bool  { return true }
func (stopWorld16) BackgroundJobsCount(ports.RunID) (uint32, bool)              { return 0, true }
func (stopWorld16) StopPreview(context.Context, ports.BotID, *ports.HostFence) bool {
	return true
}
func (stopWorld16) RestartInProgress(ports.BotID) bool                { return false }
func (stopWorld16) CancelAPIErrorNudge(ports.BotID)                   {}
func (stopWorld16) ReconcileHost(context.Context, ports.HostID) error { return nil }
func (stopWorld16) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error) {
	return nil, nil
}
func (stopWorld16) CodexPartialReply(string, []string) (string, bool) { return "", false }
func (stopWorld16) RecordDelivery(context.Context, ports.BotID, ports.TurnID, stop.DeliveryRecord, string) {
}
func (stopWorld16) RestoreAgyEcho(context.Context, ports.HostFence, ports.SessionID, string) {}
func (stopWorld16) ClearAgyBusy(context.Context, ports.RunID) error                          { return nil }
func (stopWorld16) ClearAgyBusyForFailedTurn(context.Context, ports.TurnID) error            { return nil }
func (stopWorld16) ObserveIdle(ports.RunID, string)                                          {}
func (stopWorld16) IdleFor(ports.RunID) (time.Duration, bool)                                { return 0, true }
func (stopWorld16) LocalTranscriptAllowed(context.Context, db.Bot, string) bool              { return true }
func (stopWorld16) CodexInterruptedAfter(context.Context, db.Bot, db.Run, []string) bool {
	return false
}
func (stopWorld16) RevokeOrphanedQueuedTurns(context.Context, ports.BotID, string) []ports.TurnID {
	return nil
}
func (stopWorld16) WithdrawWaitingTx(context.Context, db.CoreConn, ports.BotID) ([]stop.Withdrawn, error) {
	return nil, nil
}

type stopHosts16 struct{ *portstest.FakeHostRuntime }

func (h stopHosts16) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	now, err := h.CurrentFence(ctx, fence.HostID)
	if err != nil || now == nil || !now.SameAuthority(fence) {
		return false, nil
	}
	return true, fn(ctx)
}

func (g *rig16) api() APIBots {
	g.t.Helper()
	if g.stop == nil {
		log := &portstest.CallLog{}
		hosts := portstest.NewFakeHostRuntime(log)
		fence := ports.HostFence{HostID: "local", Generation: 1}
		hosts.SetFence("local", fence)
		tasks := appstate.NewBackground()
		g.t.Cleanup(func() {
			tasks.Stop()
			tasks.Wait()
		})
		world := stopWorld16{}
		svc, err := stop.New(stop.Deps{Store: g.store, Locks: g.locks, Herdr: portstest.NewFakeHerdrPort(log), Hosts: stopHosts16{hosts},
			Clock: portstest.NewFakeClock(1_700_000_000_000), Tasks: tasks, FS: localfs.New(), Transcripts: portstest.NewFakeTranscriptAccess(),
			Events: world, Status: world, Watches: messages.NewPaneWatches(), Queue: world, Runtime: world, Turns: world,
			Race: func(point, id string) {
				if fn, ok := g.races.LoadAndDelete(point + "|" + id); ok {
					fn.(func())()
				}
			},
			API: APIBots{Runtime: g.rt, Recover: g.recoverUnknown, BeginTx: func(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error) {
				if g.beginTx != nil {
					return g.beginTx(ctx, key, mode, shutdown)
				}
				return g.stop.APIBeginStopTransaction(ctx, key, mode, shutdown)
			}}})
		if err != nil {
			g.t.Fatal(err)
		}
		g.stop = svc
	}
	return APIBots{Runtime: g.rt, Recover: g.recoverUnknown, BeginTx: func(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error) {
		if g.beginTx != nil {
			return g.beginTx(ctx, key, mode, shutdown)
		}
		return g.stop.APIBeginStopTransaction(ctx, key, mode, shutdown)
	}}
}

func (g *rig16) recoverUnknown(ctx context.Context, run ports.RunID) error {
	_, err := db.APIBotRecoverUnknown(ctx, g.store, run)
	return err
}

func (g *rig16) stopBot(bot string) (bool, error) {
	g.api()
	return g.stop.StopBot(context.Background(), bot)
}

func (g *rig16) lifecycleLockHeld(bot string) bool {
	guard, ok := g.locks.TryLockBot(bot)
	if ok {
		guard.Unlock()
	}
	return !ok
}

func (g *rig16) scan() error {
	return RetentionScanOnce(context.Background(), g.rt, g.store, g.locks)
}

func (g *rig16) beginStop(k FullKey, mode stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	return g.api().BeginStop(context.Background(), stop.APIRunKey{BotID: k.BotID, RunID: k.RunID}, mode)
}

var (
	userStop16     = stop.APIBeginStopMode{}
	withdrawStop16 = stop.APIBeginStopMode{Withdraw: true}
)
