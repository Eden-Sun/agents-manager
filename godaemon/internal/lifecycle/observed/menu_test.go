package observed

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const menuSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','observed','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, agent_status_since, pane_id, herdr_session, started_at, host)
  VALUES ('r','b','running','idle','2020-01-01T00:00:00.000Z','pane','test','2020-01-01T00:00:00.000Z','local');
`

const (
	menuIdle   = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n"
	menuChoice = "Choose an option\n❯ 1. First\n  2. Second\n"
	permission = "────────────────────────────────\n Bash command\n echo fixture\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n"
	readError  = "__READ_ERROR__"
)

type menuEnv struct {
	t      *testing.T
	tr     *Tracker
	store  *db.CoreStore
	clock  *portstest.FakeClock
	locks  *appstate.BotLocks
	mu     sync.Mutex
	screen string
	pushed int
	turn   string
}

type menuClient struct{ e *menuEnv }

func (c menuClient) Fence() ports.HostFence { return ports.HostFence{HostID: "local", Generation: 1} }
func (c menuClient) Read(_ context.Context, pane, source string, _ uint32) (PaneRead, error) {
	c.e.mu.Lock()
	defer c.e.mu.Unlock()
	if c.e.screen == readError {
		return PaneRead{}, errors.New("read failed")
	}
	return PaneRead{Text: c.e.screen, PaneID: pane, Source: source, Format: "text"}, nil
}
func (c menuClient) AgentStatus(context.Context, string) (string, bool, error) {
	return "idle", true, nil
}

type menuHost struct{ e *menuEnv }

func (h menuHost) ClientFor(context.Context, db.Run) (Client, error) { return menuClient(h), nil }
func (h menuHost) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}
func (h menuHost) TargetEpoch(context.Context, ports.HostFence) (int64, bool) { return 1, true }
func (h menuHost) BotStatusChanged(context.Context, ports.BotID) {
	h.e.mu.Lock()
	h.e.pushed++
	h.e.mu.Unlock()
}
func (h menuHost) ScheduleFlushQueued(ports.BotID)                {}
func (h menuHost) KnownBackgroundJobs(ports.RunID) (uint32, bool) { return 0, true }
func (h menuHost) BlockedReasonSet(ports.RunID) bool              { return false }
func (h menuHost) ForgetBlockedReason(ports.RunID)                {}
func (h menuHost) ForgetChildAlerts(ports.BotID)                  {}

func newMenuEnv(t *testing.T) *menuEnv {
	t.Helper()
	store, _ := testdb.ShadowStore(t, menuSeed)
	e := &menuEnv{t: t, store: store, screen: menuChoice, locks: appstate.NewBotLocks()}
	e.clock = portstest.NewFakeClock(time.Now().UnixMilli())
	e.tr = New(Deps{Store: store, Clock: e.clock, Locks: e.locks, Host: menuHost{e}, Screen: fakeScreen{},
		Compacting: compacting.New(), Interrupt: "interrupted by user"})
	e.turn = db.NewULID()
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,'c','r','web','in_flight','ok',?)", e.turn, db.Now())
	return e
}

func (e *menuEnv) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *menuEnv) run() db.Run {
	e.t.Helper()
	var r *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](context.Background(), q, "r")
		return err
	}); err != nil || r == nil {
		e.t.Fatal(err)
	}
	return *r
}

func (e *menuEnv) status() string { return e.run().AgentStatus }

func (e *menuEnv) set(screen string) {
	e.mu.Lock()
	e.screen = screen
	e.mu.Unlock()
}

func (e *menuEnv) observe() {
	e.t.Helper()
	if _, err := e.tr.ObserveMenu(context.Background(), e.run()); err != nil {
		e.t.Fatal(err)
	}
}

func newPermissionEnv(t *testing.T) *menuEnv {
	e := newMenuEnv(t)
	e.exec("UPDATE runs SET native_session_id='native-1',agent_status='working' WHERE id='r'")
	e.set(permission)
	return e
}

func (e *menuEnv) notify(at time.Time) error {
	return e.tr.ObservePermissionNotification(context.Background(), e.run(), at)
}

func TestPermissionNotificationWakesFreshScreenAndReplayIsIdempotent(t *testing.T) {
	e := newPermissionEnv(t)
	if _, ok := tuiprompts.PermissionPrompt(permission); !ok {
		t.Fatal("the fixture must be a permission prompt")
	}
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "blocked", "a permission notification blocks the run")
	since := e.run().AgentStatusSince
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !eqp(e.run().AgentStatusSince, since) {
		t.Fatal("a replay must not move agent_status_since")
	}
	var inFlight *db.Turn
	_ = e.store.Read(func(q db.CoreConn) (err error) {
		inFlight, err = db.InFlightTurn(context.Background(), q, "r")
		return err
	})
	if inFlight == nil || inFlight.ID != e.turn {
		t.Fatalf("the turn stays in flight, got %+v", inFlight)
	}
	eq(t, e.pushed, 1, "one bot_status")
}

func TestPermissionNotificationRetriesWhenBotLockIsBusy(t *testing.T) {
	e := newPermissionEnv(t)
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.notify(e.clock.Now()); err == nil {
		t.Fatal("a busy bot lock must be an error so the hook is retried")
	}
	eq(t, e.status(), "working", "nothing written while busy")
	guard.Unlock()
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "blocked", "the retry blocks")
}

func TestPermissionNotificationRejectsOldOrUnrelatedInput(t *testing.T) {
	e := newPermissionEnv(t)
	if err := e.notify(e.clock.Now().Add(-300 * time.Second)); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "a notification older than two minutes")
	e.set(menuIdle)
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "no prompt on screen")
	e.set(menuChoice)
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "a plain choice menu is not a permission prompt")
}

func TestLatePermissionNotificationCannotReopenATerminalTurn(t *testing.T) {
	e := newPermissionEnv(t)
	e.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", db.Now(), e.turn)
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "a closed turn is not reopened")
	if e.tr.MenuOwned("r") {
		t.Fatal("no receipt")
	}
}

func TestPermissionNotificationCannotReopenATurnCompletedDuringRead(t *testing.T) {
	e := newPermissionEnv(t)
	e.tr.beforeMenuCAS = func(string) {
		e.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", db.Now(), e.turn)
	}
	if err := e.notify(e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "the CAS sees the closed turn")
	if e.tr.MenuOwned("r") {
		t.Fatal("no receipt")
	}
}

func TestPermissionNotificationCannotCrossSessionOrRunChangeDuringRead(t *testing.T) {
	for _, change := range []string{"UPDATE runs SET native_session_id='new-session' WHERE id='r'", "UPDATE runs SET state='stopped' WHERE id='r'"} {
		e := newPermissionEnv(t)
		e.tr.beforeMenuCAS = func(string) { e.exec(change) }
		if err := e.notify(e.clock.Now()); err != nil {
			t.Fatal(err)
		}
		eq(t, e.status(), "working", change)
		if e.tr.MenuOwned("r") {
			t.Fatalf("%s: no receipt", change)
		}
	}
}

func TestP63SyntheticInFlightMenuIsBlocked(t *testing.T) {
	e := newMenuEnv(t)
	e.observe()
	eq(t, e.status(), "blocked", "an in-flight menu should be visible")
}

func TestInFlightMenuBlocksOnlyDeliveredTurnAndClearsAfterTwoReads(t *testing.T) {
	e := newMenuEnv(t)
	e.exec("UPDATE turns SET delivery='pending' WHERE id=?", e.turn)
	e.observe()
	eq(t, e.status(), "idle", "an undelivered turn is not blocked")
	e.exec("UPDATE turns SET delivery='ok' WHERE id=?", e.turn)
	e.observe()
	eq(t, e.status(), "blocked", "a delivered turn is blocked")
	e.set(menuIdle)
	e.observe()
	eq(t, e.status(), "blocked", "one clear read is not enough")
	e.set(readError)
	e.observe()
	e.set(menuIdle)
	e.observe()
	eq(t, e.status(), "blocked", "a failed read resets the count")
	e.observe()
	eq(t, e.status(), "unknown", "two clear reads in a row release")
	if e.tr.MenuOwned("r") {
		t.Fatal("the receipt is dropped on release")
	}
}

func TestInFlightMenuReceiptCannotRestoreANewTurn(t *testing.T) {
	e := newMenuEnv(t)
	e.observe()
	eq(t, e.status(), "blocked", "blocked")
	e.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", db.Now(), e.turn)
	e.set(menuIdle)
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,'c','r','web','in_flight','ok',?)", db.NewULID(), db.IsoIn(1))
	e.observe()
	e.observe()
	eq(t, e.status(), "blocked", "a receipt for an older turn cannot release")
	if e.tr.MenuOwned("r") {
		t.Fatal("the stale receipt is dropped")
	}
}

func TestDelayedInFlightMenuReadCannotBlockANewTurn(t *testing.T) {
	e := newMenuEnv(t)
	e.tr.beforeMenuCAS = func(string) {
		e.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", db.Now(), e.turn)
		e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,'c','r','web','in_flight','ok',?)", db.NewULID(), db.IsoIn(1))
	}
	e.observe()
	eq(t, e.status(), "idle", "a read delayed past a new turn cannot block it")
	if e.tr.MenuOwned("r") {
		t.Fatal("no receipt")
	}
}

func TestTheMenuSQLIsTakenVerbatimFromRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/observed_status.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(string(raw)), " ")
	for _, s := range []string{sqlMenuLatestTurn, sqlMenuLatestID, sqlMenuSince, sqlMenuBlock, sqlMenuRelease} {
		if !strings.Contains(src, strings.Join(strings.Fields(s), " ")) {
			t.Errorf("not in observed_status.rs: %s", s)
		}
	}
}
