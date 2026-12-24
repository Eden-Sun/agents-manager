package controller

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type promptCall struct {
	Bot, Text, CRID string
	From            *string
	Class           ports.QueueClass
}

type fakeTurns struct {
	mu        sync.Mutex
	prompts   []promptCall
	relayed   []promptCall
	blockCtx  bool
	reply     func(promptCall) (ports.PromptOut, error)
	notifyOut func(promptCall) (ports.PromptOut, error)
	revoked   []string
	revokeErr error
	announced []string
	blocking  map[string]*quota.LimitHit
}

func (f *fakeTurns) PromptRelayedQueueable(ctx context.Context, bot, text, crid string, from *string, qc ports.QueueClass) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := promptCall{bot, text, crid, from, qc}
	f.prompts = append(f.prompts, call)
	if f.blockCtx {
		<-ctx.Done()
		return ports.PromptOut{}, ctx.Err()
	}
	if f.reply != nil {
		return f.reply(call)
	}
	return ports.PromptOut{TurnID: "turn-" + crid, Delivery: "delivered"}, nil
}

func (f *fakeTurns) PromptRelayed(_ context.Context, bot, text, crid string, _ []string, from *string) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := promptCall{Bot: bot, Text: text, CRID: crid, From: from}
	f.relayed = append(f.relayed, call)
	if f.notifyOut != nil {
		return f.notifyOut(call)
	}
	return ports.PromptOut{TurnID: "notify-turn", Delivery: "delivered"}, nil
}

func (f *fakeTurns) RevokeQueuedTurn(_ context.Context, turn, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revokeErr != nil {
		return false, f.revokeErr
	}
	f.revoked = append(f.revoked, turn)
	return true, nil
}

func (f *fakeTurns) AnnounceRevoked(_ context.Context, turn string, _ queue.Revoked) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.announced = append(f.announced, turn)
}

func (f *fakeTurns) BlockingQuotaHit(_ context.Context, _, turn string) (*quota.LimitHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.blocking[turn], nil
}

func (f *fakeTurns) promptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

type fakeQuota struct {
	mu       sync.Mutex
	hits     map[string]*quota.LimitHit
	hitErr   map[string]error
	resets   map[string]string
	models   map[string]string
	cleared  map[string]time.Time
	held     map[string]bool
	readings map[string]*quota.Quota
	seeded   []seedCall
	identErr error
}

type seedCall struct {
	Host, Base, Until string
	Bucket            *string
}

func newFakeQuota() *fakeQuota {
	return &fakeQuota{hits: map[string]*quota.LimitHit{}, hitErr: map[string]error{}, resets: map[string]string{}, models: map[string]string{}, cleared: map[string]time.Time{}, held: map[string]bool{}, readings: map[string]*quota.Quota{}}
}

func (f *fakeQuota) TryLimitHitForBot(_ context.Context, bot string) (*quota.LimitHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hitErr[bot]; err != nil {
		return nil, err
	}
	return f.hits[bot], nil
}

func (f *fakeQuota) NextResetForBot(_ context.Context, bot string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.resets[bot]; ok {
		return &r, nil
	}
	return nil, nil
}

func (f *fakeQuota) BillingIdentity(context.Context, string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.identErr != nil {
		return nil, f.identErr
	}
	id := "cc0"
	return &id, nil
}

func (f *fakeQuota) QuotaBaseForHost(_ context.Context, _ string, kind string, identity *string) (string, error) {
	if identity == nil {
		return kind, nil
	}
	return kind + ":" + *identity, nil
}

func (f *fakeQuota) SeedLimitHit(_ context.Context, host, base, until, _ string, bucket *string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seeded = append(f.seeded, seedCall{host, base, until, bucket})
	return true, nil
}

func (f *fakeQuota) RunningModel(_ context.Context, bot string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.models[bot]; ok {
		return &m, nil
	}
	return nil, nil
}

func (f *fakeQuota) LimitClearedSince(_ context.Context, bot string, since time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.cleared[bot]
	return ok && t.After(since), nil
}

func (f *fakeQuota) QuotaReading(_ context.Context, key string) (*quota.Quota, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readings[key], nil
}

func (f *fakeQuota) QuotaRecentlyHeld(bot string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[bot]
}

func (f *fakeQuota) setHit(bot string, hit *quota.LimitHit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits[bot] = hit
}

type fakeJudge struct {
	mu      sync.Mutex
	settled []string
	sweeps  int
}

func (f *fakeJudge) ShadowSettled(_ context.Context, id, _ string, _ *string, status string, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settled = append(f.settled, id+":"+status)
	return nil
}

func (f *fakeJudge) StuckSweep(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	return nil
}

type fakeMaint struct {
	mu         sync.Mutex
	held       *ports.WindowHeld
	unreadable bool
}

func (f *fakeMaint) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreadable {
		return nil, &ports.WindowUnreadable{Resource: "restart", Error: "boom"}, nil
	}
	return f.held, nil, nil
}

type fakeFaults struct {
	mu sync.Mutex
	m  map[string]policy.RoleFault
}

func (f *fakeFaults) Snapshot(role string) (policy.RoleFault, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[role]
	return v, ok
}

func (f *fakeFaults) NoteNotifyRound(role string, failed map[string]struct{}, anyCompleted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]policy.RoleFault{}
	}
	v := f.m[role]
	policy.NoteNotifyRound(&v, failed, anyCompleted)
	f.m[role] = v
}

type fakeSwitch struct {
	calls []string
}

func (f *fakeSwitch) SwitchSupervisorCandidate(_ context.Context, next, _ string, _ *string) (bool, error) {
	f.calls = append(f.calls, next)
	return true, nil
}

type emitted struct {
	mu   sync.Mutex
	list []map[string]any
}

func (e *emitted) emit(_ string, p map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, p)
}

type env struct {
	t      *testing.T
	ctx    context.Context
	s      *db.CoreStore
	turns  *fakeTurns
	quota  *fakeQuota
	judge  *fakeJudge
	maint  *fakeMaint
	faults *fakeFaults
	sw     *fakeSwitch
	ev     *emitted
	cfg    Config
	c      *Controller
}

func shadowStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newEnv(t *testing.T, seed string) *env {
	t.Helper()
	e := &env{
		t: t, ctx: context.Background(), s: shadowStore(t, seed),
		turns: &fakeTurns{blocking: map[string]*quota.LimitHit{}}, quota: newFakeQuota(), judge: &fakeJudge{},
		maint: &fakeMaint{}, faults: &fakeFaults{}, sw: &fakeSwitch{}, ev: &emitted{},
		cfg: Config{NotifyIntervalSecs: 0, NotifyAckDeadlineSecs: 1800, NotifyMaxAttempts: 5, AssignmentQueueWaitSecs: 1800},
	}
	if _, err := store.GetOrInit(e.ctx, e.s); err != nil {
		t.Fatal(err)
	}
	e.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	for _, b := range [][2]string{{"patrol", "AGM"}, {"resp", "AGM-responder"}, {"w1", "fixer"}, {"w2", "builder"}} {
		e.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc0',?,?)", b[0], b[1], "tok-"+b[0], db.Now())
	}
	if err := store.SetEnv(e.ctx, e.s, "patrol", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
	c, err := New(Deps{
		Store: e.s, Turns: e.turns, Quota: e.quota, Judge: e.judge, Maint: e.maint, Faults: e.faults, Switch: e.sw,
		Config: func() Config { return e.cfg }, Emit: e.ev.emit, Lock: NewOpLock(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.c = c
	return e
}

func (e *env) configureResponder() {
	e.t.Helper()
	if err := store.SetRoleEnv(e.ctx, e.s, store.RoleResponder, "resp", "p", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.s.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) str(stmt string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	err := e.s.Read(func(q db.CoreConn) error {
		return scanOne(e.ctx, q, stmt, args, &v)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "<none>"
	}
	if err != nil {
		e.t.Fatal(err)
	}
	if !v.Valid {
		return "<null>"
	}
	return v.String
}

func (e *env) num(stmt string, args ...any) int64 {
	e.t.Helper()
	var v int64
	if err := e.s.Read(func(q db.CoreConn) error {
		return scanOne(e.ctx, q, stmt, args, &v)
	}); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) assign(crid, target, text string) store.Assignment {
	e.t.Helper()
	a, err := store.InsertAssignmentLinked(e.ctx, e.s, store.NewAssignment{TargetBotID: target, ClientRequest: crid, Text: text, ExpectsReview: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return *a
}

func (e *env) get(id string) store.Assignment {
	e.t.Helper()
	a, err := e.c.assignment(e.ctx, id)
	if err != nil || a == nil {
		e.t.Fatalf("assignment %s: %v", id, err)
	}
	return *a
}

func (e *env) runTurn(bot, run, conv, turn, status, agentStatus string) {
	e.t.Helper()
	now := db.Now()
	e.exec("INSERT OR IGNORE INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running',?,?)", run, bot, agentStatus, now)
	e.exec("INSERT OR IGNORE INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", conv, bot, now)
	e.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES (?,?,?,'web',?,?)", turn, conv, run, status, now)
}

var errBoom = errors.New("disk I/O error")
