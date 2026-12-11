package rolefaults

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var _ controller.RoleFaults = (*Table)(nil)

const notLoggedIn = "❯ hi\n⎿  Not logged in · Please run /login\n\n❯ \n"

type fakePanes struct {
	mu     sync.Mutex
	screen map[string]string
	err    error
}

func (f *fakePanes) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakePanes) ReadRunPane(_ context.Context, _ ports.BotID, _ *ports.SessionID, pane string, _ ports.PaneReadSource, _ uint32) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.screen[pane]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

type fakeQuota struct {
	mu       sync.Mutex
	stale    map[string]bool
	readings map[string]*quota.Quota
	keys     []string
	baseErr  error
	readErr  error
}

func (f *fakeQuota) QuotaBaseForHost(_ context.Context, _ string, kind string, identity *string) (string, error) {
	if f.baseErr != nil {
		return "", f.baseErr
	}
	if identity == nil {
		return kind, nil
	}
	return kind + ":" + *identity, nil
}

func (f *fakeQuota) QuotaStale(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key)
	return f.stale[key]
}

func (f *fakeQuota) QuotaReading(_ context.Context, key string) (*quota.Quota, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.readings[key], nil
}

type env struct {
	t     *testing.T
	ctx   context.Context
	s     *db.CoreStore
	panes *fakePanes
	quota *fakeQuota
	tbl   *Table
}

func newEnv(t *testing.T) *env {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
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
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), s: s, panes: &fakePanes{screen: map[string]string{}}, quota: &fakeQuota{stale: map[string]bool{}, readings: map[string]*quota.Quota{}}}
	e.tbl, err = New(Deps{Store: s, Panes: e.panes, Quota: e.quota, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrInit(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	e.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	return e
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

func (e *env) configure(role store.Role) string {
	e.t.Helper()
	bot := "bot-" + role.AsStr()
	e.exec("INSERT OR IGNORE INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc1',?,?)", bot, bot, "t-"+bot, db.Now())
	var err error
	if role == store.RolePatrol {
		err = store.SetEnv(e.ctx, e.s, bot, "p", "/tmp")
	} else {
		err = store.SetRoleEnv(e.ctx, e.s, role, bot, "p", "/tmp")
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return bot
}

func (e *env) run(bot, pane string) {
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at) VALUES ('run-'||?,?,'running','idle',NULLIF(?,''),?)", bot, bot, pane, db.Now())
}

func turns(ids ...string) map[string]struct{} {
	m := map[string]struct{}{}
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return m
}

func (e *env) snap(role store.Role) (policy.RoleFault, bool) { return e.tbl.Snapshot(role.AsStr()) }

func TestNewRefusesMissingDependencies(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
	e := newEnv(t)
	full := Deps{Store: e.s, Panes: e.panes, Quota: e.quota}
	for name, d := range map[string]Deps{
		"Store": {Panes: full.Panes, Quota: full.Quota},
		"Panes": {Store: full.Store, Quota: full.Quota},
		"Quota": {Store: full.Store, Panes: full.Panes},
	} {
		if tbl, err := New(d); !errors.Is(err, ErrMissingDeps) || tbl != nil || err.Error() != ErrMissingDeps.Error()+": "+name {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := New(full); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnreadableHostIsNoEvidenceOfABlankQuota(t *testing.T) {
	e := newEnv(t)
	e.configure(store.RoleResponder)
	var bot *db.Bot
	if err := e.s.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](e.ctx, q, "bot-responder")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	if blank, ok := e.tbl.quotaIsBlank(ctx, *bot); blank || ok {
		t.Fatalf("讀不到主機不是額度空白的證據: blank=%v ok=%v", blank, ok)
	}
	if len(e.quota.keys) != 0 {
		t.Fatalf("讀不到主機就不該去查額度: %v", e.quota.keys)
	}
}

func TestAnUnreadableRoleSettingCountsAsConfigured(t *testing.T) {
	e := newEnv(t)
	if e.tbl.isConfigured(e.ctx, store.RoleResponder) {
		t.Fatal("沒設定就是沒設定")
	}
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	if !e.tbl.isConfigured(ctx, store.RoleResponder) {
		t.Fatal("讀不到角色設定要當成已設定，否則會把已開著的 incident 誤關")
	}
}

func TestANonClaudeRoleBotIsNeverJudgedLoggedOut(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES ('bot-responder','p','bot-responder','codex','cc1','t-x',?)", db.Now())
	bot := e.configure(store.RoleResponder)
	e.run(bot, "pane-r")
	e.panes.screen["pane-r"] = notLoggedIn
	e.quota.stale[quota.QuotaKey("local", "codex:cc1")] = true
	e.quota.stale[quota.QuotaKey("local", "claude:cc1")] = true
	e.tbl.Refresh(e.ctx)
	if f, _ := e.snap(store.RoleResponder); f.Reason != nil || f.ProbeFailed {
		t.Fatalf("codex 角色 bot 引用登入失效那句、額度又空白，也不是 needs_login: %+v", f)
	}
}

func TestAQuotaThatCannotBeReadIsNoEvidence(t *testing.T) {
	for name, broke := range map[string]func(*fakeQuota){
		"base":    func(q *fakeQuota) { q.baseErr = errors.New("no identity") },
		"reading": func(q *fakeQuota) { q.readErr = errors.New("quota down") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			bot := e.configure(store.RoleResponder)
			e.run(bot, "pane-r")
			e.panes.screen["pane-r"] = notLoggedIn
			key := quota.QuotaKey("local", "claude:cc1")
			e.quota.stale[key] = true
			e.tbl.Refresh(e.ctx)
			before, _ := e.snap(store.RoleResponder)
			if before.Reason == nil || *before.Reason != policy.ReasonNeedsLogin {
				t.Fatal("前提：上一拍是 needs_login")
			}
			e.quota.stale[key] = false
			broke(e.quota)
			e.tbl.Refresh(e.ctx)
			f, _ := e.snap(store.RoleResponder)
			if !f.ProbeFailed || f.Reason == nil || *f.Reason != policy.ReasonNeedsLogin || f.Since == nil || *f.Since != *before.Since {
				t.Fatalf("額度讀不到＝沒有證據：要標 ProbeFailed 並保留上一拍: %+v", f)
			}

			fresh := newEnv(t)
			bot = fresh.configure(store.RoleResponder)
			fresh.run(bot, "pane-r")
			fresh.panes.screen["pane-r"] = notLoggedIn
			broke(fresh.quota)
			fresh.tbl.Refresh(fresh.ctx)
			if g, _ := fresh.snap(store.RoleResponder); !g.ProbeFailed || g.Reason != nil {
				t.Fatalf("沒有前一拍時也不能憑空判 needs_login: %+v", g)
			}
		})
	}
}

func TestTwoInterleavedBrokenTurnsNeverReachTheThreshold(t *testing.T) {
	e := newEnv(t)
	for range 5 {
		e.tbl.NoteNotifyRound("responder", turns("A", "B"), false)
	}
	if f, _ := e.snap(store.RoleResponder); len(f.FailedTurns) != 2 {
		t.Fatalf("只有兩個壞回合，掃幾輪都還是兩個: %d", len(f.FailedTurns))
	}
	e.tbl.NoteNotifyRound("responder", turns("C"), false)
	if f, _ := e.snap(store.RoleResponder); len(f.FailedTurns) != policy.NotifyStallLimit {
		t.Fatal("third distinct turn")
	}
}

func TestARoundWithAnyCompletedTurnResetsRegardlessOfOrder(t *testing.T) {
	e := newEnv(t)
	e.tbl.NoteNotifyRound("responder", turns("A", "B"), false)
	e.tbl.NoteNotifyRound("responder", turns("C"), true)
	if f, _ := e.snap(store.RoleResponder); len(f.FailedTurns) != 0 {
		t.Fatal("這一輪有回合跑完：通的")
	}
	e.tbl.NoteNotifyRound("some-bot", turns("t9"), false)
	if _, ok := e.tbl.Snapshot("some-bot"); ok {
		t.Fatal("not watched")
	}
	e.tbl.NoteNotifyRound("patrol", turns(), false)
	if _, ok := e.snap(store.RolePatrol); ok {
		t.Fatal("an empty round leaves no entry")
	}
}

func TestASnapshotIsACopy(t *testing.T) {
	e := newEnv(t)
	e.tbl.NoteNotifyRound("responder", turns("A"), false)
	f, _ := e.snap(store.RoleResponder)
	f.FailedTurns["B"] = struct{}{}
	if g, _ := e.snap(store.RoleResponder); len(g.FailedTurns) != 1 {
		t.Fatal("callers cannot mutate the table")
	}
}

func TestAConfiguredRoleWithoutAnActiveRunIsNotBlindAndResolvesIncidents(t *testing.T) {
	e := newEnv(t)
	e.configure(store.RoleResponder)
	e.tbl.Refresh(e.ctx)
	f, ok := e.snap(store.RoleResponder)
	if !ok || f.ProbeFailed || f.Reason != nil || e.tbl.Reason(store.RoleResponder) != nil {
		t.Fatalf("沒有 active run 是已知的 no_run 狀態: %+v", f)
	}
	st := health.ReadRoleState(e.ctx, e.s, store.RoleResponder, e.tbl.Reason)
	if r, _ := st.UnavailableReason(); r != health.ReasonNoRun {
		t.Fatalf("no_run: %+v", st)
	}
	p := health.Observe(e.ctx, e.s, health.ObserveSources{RoleFault: e.tbl.View}, health.NewThresholds(300, 300, 300, 5, 300))
	for _, k := range p.Failed {
		if k == health.KindRoleUnavailable {
			t.Fatal("a known no_run state must not be reported as blind")
		}
	}
	for _, o := range p.Seen {
		if o.Kind == health.KindRoleUnavailable {
			t.Fatalf("no_run must allow both role incidents to resolve: %+v", o)
		}
	}
}

func TestNotifyStallingIsAFaultEvenWhenTheScreenCannotBeRead(t *testing.T) {
	e := newEnv(t)
	bot := e.configure(store.RoleResponder)
	e.run(bot, "")
	e.tbl.NoteNotifyRound("responder", turns("t1", "t2"), false)
	e.tbl.Refresh(e.ctx)
	if e.tbl.Reason(store.RoleResponder) != nil {
		t.Fatal("還沒到門檻")
	}
	e.tbl.NoteNotifyRound("responder", turns("t3"), false)
	e.tbl.Refresh(e.ctx)
	if r := e.tbl.Reason(store.RoleResponder); r == nil || *r != policy.ReasonNotifyStalled {
		t.Fatal("stalled")
	}
	if f, _ := e.snap(store.RoleResponder); f.Since == nil {
		t.Fatal("要記下第一次看到的時間")
	}
	e.tbl.NoteNotifyRound("responder", turns(), true)
	e.tbl.Refresh(e.ctx)
	if f, _ := e.snap(store.RoleResponder); !f.ProbeFailed || f.Reason != nil {
		t.Fatalf("畫面仍然讀不到、但恢復了: %+v", f)
	}
}

func TestPatrolFaultsUseTheBotRegisteredBySupervisorSetup(t *testing.T) {
	e := newEnv(t)
	bot := e.configure(store.RolePatrol)
	e.run(bot, "pane-p")
	e.panes.screen["pane-p"] = "❯ \n"
	e.tbl.NoteNotifyRound("patrol", turns("t1", "t2", "t3"), false)
	e.tbl.Refresh(e.ctx)
	f, ok := e.snap(store.RolePatrol)
	if !ok || f.Reason == nil || *f.Reason != policy.ReasonNotifyStalled {
		t.Fatalf("configured patrol must be watched: %+v", f)
	}
	st := health.ReadRoleState(e.ctx, e.s, store.RolePatrol, e.tbl.Reason)
	if r, _ := st.UnavailableReason(); r != policy.ReasonNotifyStalled {
		t.Fatalf("%+v", st)
	}
	p := health.Observe(e.ctx, e.s, health.ObserveSources{RoleFault: e.tbl.View}, health.NewThresholds(300, 300, 300, 5, 300))
	var detail map[string]any
	for _, o := range p.Seen {
		if o.Kind == health.KindRoleUnavailable && o.Resource == "patrol" {
			_ = json.Unmarshal([]byte(o.Detail), &detail)
		}
	}
	if detail["bot_id"] != bot || detail["reason"] != policy.ReasonNotifyStalled {
		t.Fatalf("patrol fault must appear in the incident probe: %v", detail)
	}
}

func TestARoleThatWasNeverSetUpLeavesNoEntryBehind(t *testing.T) {
	e := newEnv(t)
	e.configure(store.RoleResponder)
	e.tbl.Refresh(e.ctx)
	if _, ok := e.snap(store.RoleResponder); !ok {
		t.Fatal("configured")
	}
	if _, ok := e.snap(store.RolePatrol); ok {
		t.Fatal("沒建過巡檢：不留紀錄")
	}
	e.exec("UPDATE supervisor_roles SET bot_id=NULL")
	e.tbl.Refresh(e.ctx)
	if _, ok := e.snap(store.RoleResponder); ok {
		t.Fatal("不再建立就不留陳舊的結論")
	}
}

func TestALoggedOutScreenNeedsABlankQuotaToCount(t *testing.T) {
	e := newEnv(t)
	bot := e.configure(store.RoleResponder)
	e.run(bot, "pane-r")
	e.panes.screen["pane-r"] = notLoggedIn
	e.quota.readings[quota.QuotaKey("local", "claude:cc1")] = &quota.Quota{FiveHour: &quota.Window{UsedPct: 10}}
	e.tbl.Refresh(e.ctx)
	if e.tbl.Reason(store.RoleResponder) != nil {
		t.Fatal("引用那句話、但讀數是新的：不是登入失效")
	}
	e.quota.stale[quota.QuotaKey("local", "claude:cc1")] = true
	e.tbl.Refresh(e.ctx)
	if r := e.tbl.Reason(store.RoleResponder); r == nil || *r != policy.ReasonNeedsLogin {
		t.Fatal("陳舊讀數＋登出畫面＝needs_login")
	}
	e.panes.err = errors.New("herdr down")
	e.tbl.Refresh(e.ctx)
	if f, _ := e.snap(store.RoleResponder); !f.ProbeFailed || f.Reason == nil || *f.Reason != policy.ReasonNeedsLogin {
		t.Fatal("讀不到畫面：沿用登入失效的結論")
	}
	e.panes.err = nil
	e.panes.screen["pane-r"] = "❯ \n"
	e.tbl.Refresh(e.ctx)
	if e.tbl.Reason(store.RoleResponder) != nil {
		t.Fatal("恢復")
	}
}

func TestTheQuotaKeyIsTheBotsOwnHost(t *testing.T) {
	e := newEnv(t)
	e.configure(store.RoleResponder)
	e.exec("UPDATE projects SET host='mac_builder' WHERE id='p'")
	var bot *db.Bot
	if err := e.s.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](e.ctx, q, "bot-responder")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	blank, ok := e.tbl.quotaIsBlank(e.ctx, *bot)
	if !ok || !blank || e.quota.keys[len(e.quota.keys)-1] != quota.QuotaKey("mac_builder", "claude:cc1") {
		t.Fatalf("讀得到主機就照常判（遠端那把 key 沒有讀數）: %v %v %v", blank, ok, e.quota.keys)
	}
}
