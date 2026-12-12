package supwire

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seedProject = `INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p','2026-01-01T00:00:00.000Z');`

type call struct {
	Op   string
	Args []any
}

type calls struct {
	mu  sync.Mutex
	all []call
}

func (c *calls) add(op string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = append(c.all, call{Op: op, Args: args})
}

func (c *calls) of(op string) []call {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []call
	for _, x := range c.all {
		if x.Op == op {
			out = append(out, x)
		}
	}
	return out
}

type fakePrompter struct{ log *calls }

func (f fakePrompter) PromptRelayed(_ context.Context, bot, text, crid string, attachments []string, from *string) (ports.PromptOut, error) {
	f.log.add("PromptRelayed", bot, text, crid, attachments, from)
	return ports.PromptOut{TurnID: "t-relayed", Delivery: "delivered"}, nil
}

func (f fakePrompter) PromptRelayedQueueable(_ context.Context, bot, text, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	f.log.add("PromptRelayedQueueable", bot, text, crid, from, class)
	return ports.PromptOut{TurnID: "t-queueable", Delivery: "queued"}, nil
}

func (f fakePrompter) PromptControlPlane(_ context.Context, bot, text, crid string, from *string) (ports.PromptOut, error) {
	f.log.add("PromptControlPlane", bot, text, crid, from)
	return ports.PromptOut{TurnID: "t-control"}, nil
}

type fakeQueue struct {
	log  *calls
	hit  *qm.LimitHit
	held map[string]bool
}

func (f *fakeQueue) RevokeQueuedTurn(_ context.Context, turn ports.TurnID, why string) (bool, error) {
	f.log.add("RevokeQueuedTurn", turn, why)
	return true, nil
}

func (f *fakeQueue) AnnounceRevoked(_ context.Context, turn ports.TurnID, revoked queue.Revoked) {
	f.log.add("AnnounceRevoked", turn, revoked)
}

func (f *fakeQueue) AssignmentWithdrawal(_ context.Context, turn ports.TurnID) (*string, error) {
	f.log.add("AssignmentWithdrawal", turn)
	why := "withdrawn"
	return &why, nil
}

func (f *fakeQueue) ScheduleFlushRetry(bot ports.BotID, delay time.Duration) {
	f.log.add("ScheduleFlushRetry", bot, delay)
}

func (f *fakeQueue) BlockingHit(_ context.Context, bot db.Bot, turn ports.TurnID) *qm.LimitHit {
	f.log.add("BlockingHit", bot.ID, bot.Kind, turn)
	return f.hit
}

func (f *fakeQueue) RecentlyHeld(bot ports.BotID) bool { return f.held[bot] }

type fakeStarter struct {
	log *calls
	err error
}

func (f *fakeStarter) StartBot(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	f.log.add("StartBot", bot)
	return "run-started", f.err
}

func (f *fakeStarter) StartBotLockedWith(_ context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	f.log.add("StartBotLockedWith", bot, opts)
	return "run-locked", f.err
}

type fakeStopper struct{ log *calls }

func (f fakeStopper) StopBot(_ context.Context, bot ports.BotID) (bool, error) {
	f.log.add("StopBot", bot)
	return true, nil
}

func (f fakeStopper) StopBotLockedIfIdle(_ context.Context, guard ports.BotLockGuard) (bool, error) {
	f.log.add("StopBotLockedIfIdle", guard.BotID())
	return true, nil
}

type fakeMessages struct{ log *calls }

func (f fakeMessages) Insert(_ context.Context, m messages.NewMessage) (db.Message, error) {
	f.log.add("Insert", m)
	return db.Message{ID: "m1", ConversationID: m.ConversationID, TurnID: m.TurnID, Role: m.Role, Content: m.Content, Source: m.Source, Incomplete: 1, TerminalSnapshot: m.Snapshot, CreatedAt: "2026-01-01T00:00:00.000Z"}, nil
}

type fakeBotQuota struct {
	log *calls
	hit *qm.LimitHit
}

func (f fakeBotQuota) TryLimitHitForBot(_ context.Context, bot db.Bot) (*qm.LimitHit, error) {
	f.log.add("TryLimitHitForBot", bot.ID)
	return f.hit, nil
}

func (f fakeBotQuota) RunningModel(_ context.Context, bot db.Bot) *string {
	m := "fable"
	return &m
}

func (f fakeBotQuota) BillingIdentity(_ context.Context, bot db.Bot) (*string, error) {
	return bot.Identity, nil
}

func (f fakeBotQuota) LimitClearedSince(_ context.Context, bot db.Bot, since time.Time) bool {
	f.log.add("LimitClearedSince", bot.ID, since)
	return true
}

func (f fakeBotQuota) QuotaBaseForHost(_ context.Context, host ports.HostID, kind string, identity *string) string {
	return qm.QuotaBaseForHost(fakeIdentities{}, host, kind, identity)
}

type fakeIdentities struct{}

func (fakeIdentities) IdentityForHost(string, string) (qm.IdentityCfg, bool) {
	return qm.IdentityCfg{}, false
}

func (fakeIdentities) HostToolsDetected(string) bool { return true }

type fakeQuotaStore struct {
	log    *calls
	quotas map[string]qm.Quota
	stale  map[string]bool
}

func (f *fakeQuotaStore) Get(key string) (qm.Quota, bool) {
	q, ok := f.quotas[key]
	return q, ok
}

func (f *fakeQuotaStore) IsStale(key string) bool { return f.stale[key] }

func (f *fakeQuotaStore) SeedLimitHit(host, base, until, message string, bucket *string) bool {
	f.log.add("SeedLimitHit", host, base, until, message)
	return true
}

func (f *fakeQuotaStore) Snapshot([]string) map[string]any { return map[string]any{} }

func (f *fakeQuotaStore) NoFiveHour(string) bool { return false }

type fakeBackground struct{ known map[string]uint32 }

func (f fakeBackground) Known(runID string) (uint32, bool) {
	n, ok := f.known[runID]
	return n, ok
}

func (f fakeBackground) Duration(runID string) (lcaux.BackgroundDuration, bool) {
	if _, ok := f.known[runID]; !ok {
		return lcaux.BackgroundDuration{}, false
	}
	return lcaux.BackgroundDuration{Since: 10, Secs: 20, Stuck: true}, true
}

type fakeJudge struct{ log *calls }

func (f fakeJudge) ScheduleReport(_ context.Context, settled judge.ReportSettled) {
	f.log.add("ScheduleReport", settled)
}

func (f fakeJudge) StuckSweep(context.Context) error {
	f.log.add("StuckSweep")
	return nil
}

func (f fakeJudge) ScheduleAssignment(_ context.Context, id string) {
	f.log.add("ScheduleAssignment", id)
}

type fakeDumper struct{}

func (fakeDumper) Dump(_ context.Context, host ports.HostID) (string, error) {
	return "dump of " + host, nil
}

type emitLog struct {
	mu    sync.Mutex
	kinds []string
}

func (e *emitLog) emit(kind string, _ map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.kinds = append(e.kinds, kind)
}

func (e *emitLog) has(kind string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range e.kinds {
		if k == kind {
			return true
		}
	}
	return false
}

type env struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	conn    *sql.DB
	live    string
	host    *portstest.FakeHost
	bg      *appstate.Background
	bus     *eventbus.TurnBus
	log     *calls
	emits   *emitLog
	queue   *fakeQueue
	starter *fakeStarter
	quotas  *fakeQuotaStore
	cfg     Config
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, seedProject)
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	log := &calls{}
	e := &env{
		t: t, ctx: context.Background(), store: s, conn: rw, live: live,
		host: portstest.NewFakeHost(rw, t.TempDir(), time.Now().UnixMilli()),
		bg:   appstate.NewBackground(), bus: eventbus.NewTurnBus(), log: log, emits: &emitLog{},
		queue: &fakeQueue{log: log, held: map[string]bool{}}, starter: &fakeStarter{log: log},
		quotas: &fakeQuotaStore{log: log, quotas: map[string]qm.Quota{}, stale: map[string]bool{}},
	}
	t.Cleanup(func() {
		e.bg.Stop()
		if left := e.bg.WaitFor(10 * time.Second); len(left) > 0 {
			t.Errorf("background tasks did not join: %v", left)
		}
	})
	if _, err := store.GetOrInit(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	e.cfg = Config{
		Sources: Sources{
			Store: s, Mode: ports.ModeReplay, Clock: e.host.Clock,
			Prompter:   func() Prompter { return fakePrompter{log: log} },
			Queue:      func() Queue { return e.queue },
			Starter:    func() Starter { return e.starter },
			Stopper:    func() Stopper { return fakeStopper{log: log} },
			Messages:   func() Messages { return fakeMessages{log: log} },
			BotQuota:   func() BotQuota { return fakeBotQuota{log: log} },
			QuotaStore: func() QuotaStore { return e.quotas },
			Identities: func() qm.Identities { return fakeIdentities{} },
			Background: func() BackgroundCounts { return fakeBackground{known: map[string]uint32{"run-bg": 2}} },
			Processes:  func() ProcessDumper { return fakeDumper{} },
			Judge:      func() JudgeHooks { return fakeJudge{log: log} },
		},
		Locks: e.host.BotLock, FS: e.host.LocalFS, Panes: e.host.RunPaneReader, Herdr: e.host.Herdr, HostRuntime: e.host.HostRuntime,
		TurnBus: e.bus, Spawner: e.bg, Emit: e.emits.emit,
		DataDir: t.TempDir(), PersonaDoc: "header\n---\nbody text\n", EmbeddedCLI: fixtureCLI,
		Supervisor: DefaultSupervisorConfig, Thresholds: DefaultThresholds,
	}
	return e
}

func (e *env) build() *Wiring {
	e.t.Helper()
	w, err := Build(e.cfg)
	if err != nil {
		e.t.Fatalf("Build: %v", err)
	}
	return w
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) count(stmt string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.conn.QueryRow(stmt, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return n
}

func (e *env) bot(id string) {
	e.exec("INSERT INTO bots (id, project_id, name, kind, identity, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'p',?,'claude','cc0','[]',0,1,?,?)",
		id, "name-"+id, "tok-"+id, db.Now())
}

const fixtureCLI = "#!/usr/bin/env python3\nprint('agm')\n"
