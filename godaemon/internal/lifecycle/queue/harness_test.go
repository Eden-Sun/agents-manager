package queue

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if !testing.Verbose() {
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}
	os.Exit(m.Run())
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('q','c','web','queued','pending','ping','2026-01-01T00:00:00.000Z');
`

type fakes struct {
	mu sync.Mutex
	e  *env

	held      *ports.WindowHeld
	unread    bool
	window    func(call int) (*ports.WindowHeld, bool)
	windows   int
	resume    ResumeWait
	agyBusy   bool
	grace     time.Duration
	denial    *string
	report    ClaudeReport
	receipt   ClaudeReport
	notReady  error
	clientErr error
	deliver   func(text string, waited bool) (Delivered, error)
	typed     []string
	debts     []func() error
	armed     []string
	watched   []string
	restart   bool
	gone      []string
	failErr   error
	recordErr error
	settles   []string
	unwatched []string
	exited    []string
	statuses  []string
	flushWake []string
	autoFlush bool

	hits        map[string]*quota.LimitHit
	hitErr      error
	identity    *string
	model       *string
	cleared     bool
	target      string
	restored    []string
	restoreBoom bool
}

func (f *fakes) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakes) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	f.mu.Lock()
	f.windows++
	call := f.windows
	held, unread := f.held, f.unread
	window := f.window
	f.mu.Unlock()
	if window != nil {
		held, unread = window(call)
	}
	if unread {
		return nil, &ports.WindowUnreadable{}, nil
	}
	return held, nil, nil
}

func (f *fakes) setHeld(held *ports.WindowHeld) {
	f.mu.Lock()
	f.held = held
	f.mu.Unlock()
}

func (f *fakes) windowCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.windows
}

func (f *fakes) AgyRecover(context.Context, ports.BotID, db.Turn) (bool, error) { return false, nil }
func (f *fakes) AcceptResumeMenu(context.Context, db.Run) (bool, error)         { return false, nil }
func (f *fakes) ResumeGate(context.Context, db.Bot, db.Run, string) ResumeWait  { return f.resume }
func (f *fakes) WithdrawUnlessResumed(context.Context, db.Turn, db.Run) (bool, error) {
	return false, nil
}
func (f *fakes) AgyInsert(context.Context, db.Bot, db.Run, db.Turn, db.Turn) error { return nil }
func (f *fakes) AgyRestoreBusy(context.Context, db.Run) error                      { return nil }
func (f *fakes) AgyHoldsBusy(ports.RunID, ports.TurnID) bool                       { return f.agyBusy }
func (f *fakes) InterruptGraceLeft(context.Context, db.Bot, db.Run, string) (time.Duration, bool) {
	return f.grace, f.grace > 0
}
func (f *fakes) RelayQueueDenial(context.Context, ports.TurnID) (*string, error) {
	return f.denial, nil
}
func (f *fakes) ClaudeWorkingReport(context.Context, db.Run) ClaudeReport { return f.report }
func (f *fakes) IdleReceiptState(context.Context, db.CoreConn, db.Run) (ClaudeReport, error) {
	return f.receipt, nil
}
func (f *fakes) PaneReadyForPrompt(context.Context, db.Bot, db.Run, string) error { return f.notReady }

func (f *fakes) ClientForRun(context.Context, db.Run) (RunClient, error) {
	return "client", f.clientErr
}

func (f *fakes) DeliverQueuedPrompt(_ context.Context, _ RunClient, _ db.Run, _ db.Bot, text string, waited bool) (Delivered, error) {
	result, err := Delivered{Kind: Submitted}, error(nil)
	if f.deliver != nil {
		result, err = f.deliver(text, waited)
	}
	if err != nil || result.Kind != NotAttempted {
		f.mu.Lock()
		f.typed = append(f.typed, text)
		f.mu.Unlock()
	}
	return result, err
}

func (f *fakes) typedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.typed)
}

func (f *fakes) owe(op func() error) error {
	err := op()
	if err != nil {
		f.debts = append(f.debts, op)
	}
	return err
}

func (f *fakes) settle(t *testing.T) {
	t.Helper()
	for _, op := range f.debts {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	f.debts = nil
}

func (f *fakes) CloseOwed(ctx context.Context, _ ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	if f.recordErr != nil {
		return false, f.recordErr
	}
	err := f.owe(func() error {
		return f.e.store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "UPDATE turns SET status='failed', delivery=? WHERE id=? AND status='in_flight'", delivery, turn)
			if err != nil {
				return err
			}
			if _, err := turnctl.WaitersFollowTurn(ctx, q, turn); err != nil {
				return err
			}
			_, err = messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: "c", TurnID: &turn, Role: "system", Content: note, Source: "system"})
			return err
		})
	})
	return err == nil, err
}

func (f *fakes) PutBackOwed(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, key string) error {
	return f.owe(func() error { return f.e.s.PutBack(ctx, bot, conv, turn, reason, key) })
}

func (f *fakes) ReleaseClaimOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, at string) error {
	return f.owe(func() error { return f.e.s.ReleaseClaim(ctx, bot, turn, at) })
}

func (f *fakes) DeliveredOwed(ctx context.Context, _ ports.BotID, turn ports.TurnID, r DeliveryRecord) error {
	if f.recordErr != nil {
		return f.recordErr
	}
	return f.e.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET delivery=?, delivery_verified=?, auto_resend=? WHERE id=?", r.Stored, r.Verified, r.AutoResend, turn)
		if err == nil {
			_, err = turnctl.WaitersFollowTurn(ctx, q, turn)
		}
		return err
	})
}

func (f *fakes) ArmStallAndProgress(_ context.Context, _ ports.RunID, _ ports.BotID, turn ports.TurnID) {
	f.armed = append(f.armed, turn)
}
func (f *fakes) WatchLateProof(_ ports.RunID, _ ports.BotID, turn ports.TurnID) {
	f.watched = append(f.watched, turn)
}
func (f *fakes) MarkComposerWarning(ports.RunID) bool { return true }

func (f *fakes) RestartInProgress(ports.BotID) bool { return f.restart }
func (f *fakes) NoteRunGone(_ context.Context, bot ports.BotID, _ string) {
	f.gone = append(f.gone, bot)
}
func (f *fakes) FailInFlightOrOwe(ctx context.Context, run ports.RunID, note string) error {
	if f.failErr != nil {
		return f.failErr
	}
	return f.e.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET status='failed' WHERE run_id=? AND status='in_flight'", run)
		return err
	})
}
func (f *fakes) ScheduleReconcileSettle(run ports.RunID, stuck string) {
	f.settles = append(f.settles, run+":"+stuck)
}
func (f *fakes) UnwatchRunPane(_ context.Context, host ports.HostID, run db.Run) {
	f.unwatched = append(f.unwatched, host+"/"+*run.PaneID)
}
func (f *fakes) RunExited(run ports.RunID, reason string, proof ExitProof) {
	from := "live"
	if proof.FromStopping {
		from = "stopping"
	}
	f.exited = append(f.exited, run+":"+reason+":"+from+":"+proof.At)
}

func (f *fakes) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, bot)
	return nil
}

func (f *fakes) ChildDoneAfterCompletedTurn(ports.TurnID) {}
func (f *fakes) ScheduleDeferredLive(ports.BotID)         {}
func (f *fakes) ScheduleFlushQueued(bot ports.BotID) {
	f.mu.Lock()
	f.flushWake = append(f.flushWake, bot)
	auto := f.autoFlush
	f.mu.Unlock()
	if auto {
		f.e.s.ScheduleFlushQueued(bot)
	}
}

func identityKey(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (f *fakes) TryLimitHitForBot(context.Context, db.Bot) (*quota.LimitHit, error) {
	if f.hitErr != nil {
		return nil, f.hitErr
	}
	return f.hits[identityKey(f.identity)], nil
}
func (f *fakes) RunningModel(context.Context, db.Bot) *string             { return f.model }
func (f *fakes) BillingIdentity(context.Context, db.Bot) (*string, error) { return f.identity, nil }
func (f *fakes) LimitClearedSince(context.Context, db.Bot, time.Time) bool {
	return f.cleared
}
func (f *fakes) HostTarget(context.Context, ports.HostID) (string, bool) {
	return f.target, f.target != ""
}
func (f *fakes) RestoreLimitHit(_ context.Context, _ ports.HostID, base string, hit quota.LimitHit) bool {
	if f.restoreBoom {
		panic("restore blew up")
	}
	f.restored = append(f.restored, base)
	f.hits[strings.TrimPrefix(base, "claude:")] = &hit
	return true
}
func (f *fakes) QuotaBaseForHost(_ context.Context, _ ports.HostID, kind string, identity *string) string {
	return kind + ":" + identityKey(identity)
}

type env struct {
	t     *testing.T
	s     *Service
	m     *messages.Service
	f     *fakes
	store *db.CoreStore
	raw   *sql.DB
	clock *portstest.FakeClock
	locks *appstate.BotLocks
	tasks *appstate.Background
	ws    *eventbus.Receiver[eventbus.WsEvent]
}

var template struct {
	once  sync.Once
	bytes []byte
}

func templateDB(t *testing.T) []byte {
	t.Helper()
	template.once.Do(func() {
		live, _ := testdb.Fresh(t, seed)
		path := filepath.Join(t.TempDir(), db.FileName)
		src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
			t.Fatal(err)
		}
		if template.bytes, err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	})
	if template.bytes == nil {
		t.Fatal("no template database")
	}
	return template.bytes
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live := t.TempDir()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	for _, path := range []string{db.Path(live), shadowPath} {
		if err := os.WriteFile(path, templateDB(t), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shadow, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	raw, err := sql.Open("sqlite", "file:"+shadowPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: store, raw: raw, clock: portstest.NewFakeClock(time.Now().UnixMilli()), locks: appstate.NewBotLocks()}
	e.restart("boot-1")
	return e
}

func (e *env) restart(boot string) {
	e.t.Helper()
	if e.tasks != nil {
		e.tasks.Stop()
		e.tasks.Wait()
	}
	tasks := appstate.NewBackground()
	e.tasks = tasks
	e.t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	if e.f == nil {
		e.f = &fakes{e: e, hits: map[string]*quota.LimitHit{}, report: ClaudeNoReceipt}
	}
	bus := eventbus.NewBus()
	e.ws = bus.Subscribe()
	var err error
	e.m, err = messages.New(messages.Deps{Store: e.store, Bus: bus, Turns: eventbus.NewTurnBus(), Status: e.f, Hooks: e.f, Clock: e.clock, Tasks: tasks})
	if err != nil {
		e.t.Fatal(err)
	}
	e.s, err = New(Deps{Store: e.store, Locks: e.locks, Clock: e.clock, Tasks: tasks, BootID: boot, Messages: e.m, Status: e.f,
		Maintenance: e.f, Gates: e.f, Delivery: e.f, Owed: e.f, After: e.f, Runs: e.f, Quota: e.f})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) stopTasks() {
	e.tasks.Stop()
	e.tasks.Wait()
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.raw.Exec(stmt, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) flushErr() error {
	e.t.Helper()
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		e.t.Fatal(err)
	}
	defer guard.Unlock()
	return e.s.FlushQueuedLocked(context.Background(), guard)
}

func (e *env) flush() {
	e.t.Helper()
	if err := e.flushErr(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) turn(id string) db.Turn {
	e.t.Helper()
	turn, err := db.Fetch[db.Turn](context.Background(), e.raw, id)
	if err != nil || turn == nil {
		e.t.Fatal("turn", id, err)
	}
	return *turn
}

func (e *env) state(id string) string {
	t := e.turn(id)
	run := "-"
	if t.RunID != nil {
		run = *t.RunID
	}
	return t.Status + "/" + t.Delivery + "/" + run
}

func (e *env) expect(id, want string) {
	e.t.Helper()
	if got := e.state(id); got != want {
		e.t.Fatalf("turn %s = %s, want %s", id, got, want)
	}
}

func (e *env) scalar(query string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	if err := e.raw.QueryRow(query, args...).Scan(&v); err != nil {
		e.t.Fatal(err)
	}
	return v.String
}

func (e *env) timerLeft() (time.Duration, bool) {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	t, ok := e.s.timers["b"]
	if !ok {
		return 0, false
	}
	return t.delay - e.clock.Since(t.armed), true
}

func (e *env) forgetTimer() {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	delete(e.s.timers, "b")
}

func (e *env) expectTimer() time.Duration {
	e.t.Helper()
	left, ok := e.timerLeft()
	if !ok {
		e.t.Fatal("no retry timer armed")
	}
	return left
}

func (e *env) clearBackoff() { e.exec("UPDATE turns SET next_flush_at=NULL WHERE id='q'") }

func (e *env) assignment(status string) {
	e.exec("INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, turn_id, review_reason, created_at, updated_at) VALUES ('a','agm','b','crid','x',?,'q','改主意了','t','t')", status)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

var errBoom = errors.New("boom")

func ptr[T any](v T) *T { return &v }
