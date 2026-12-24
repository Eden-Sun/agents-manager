package responder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakeQuota struct {
	s        *db.CoreStore
	readings map[string]quota.Quota
	stale    map[string]bool
	bases    map[string]string
	exempt   map[string]bool
}

func newFakeQuota(s *db.CoreStore) *fakeQuota {
	return &fakeQuota{s: s, readings: map[string]quota.Quota{}, stale: map[string]bool{}, bases: map[string]string{}}
}

func (f *fakeQuota) BillingIdentity(_ context.Context, bot db.Bot) (*string, error) {
	return bot.Identity, nil
}

func (f *fakeQuota) QuotaBaseForHost(_ context.Context, _ string, kind string, identity *string) string {
	if b, ok := f.bases[*identity]; ok {
		return b
	}
	return kind + ":" + *identity
}

func (f *fakeQuota) RunningModel(ctx context.Context, bot db.Bot) *string {
	if run, _ := activeRun(ctx, f.s, bot.ID); run != nil && run.RuntimeModel != nil {
		return run.RuntimeModel
	}
	return bot.Model
}

func (f *fakeQuota) Reading(key string) (quota.Quota, bool) {
	q, ok := f.readings[key]
	return q, ok
}

func (f *fakeQuota) Stale(key string) bool      { return f.stale[key] }
func (f *fakeQuota) NoFiveHour(key string) bool { return f.exempt[key] }

type fakeLifecycle struct {
	startErr    error
	promptBlock bool
	starts      []string
	stops       []string
	prompts     []string
	spawned     []int64
}

func (f *fakeLifecycle) StartBot(_ context.Context, botID string) error {
	f.starts = append(f.starts, botID)
	return f.startErr
}

func (f *fakeLifecycle) StopBot(_ context.Context, botID string) error {
	f.stops = append(f.stops, botID)
	return nil
}

func (f *fakeLifecycle) PromptControlPlane(ctx context.Context, botID, _, requestID, _ string) error {
	f.prompts = append(f.prompts, botID+":"+requestID)
	if f.promptBlock {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (f *fakeLifecycle) SpawnController(g int64) { f.spawned = append(f.spawned, g) }

type hookLock struct {
	sem    chan struct{}
	before func()
}

func (l *hookLock) Lock(ctx context.Context) (func(), error) {
	if l.before != nil {
		l.before()
	}
	if l.sem == nil {
		l.sem = make(chan struct{}, 1)
	}
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type testEnv struct {
	s      *db.CoreStore
	ctx    context.Context
	d      Deps
	q      *fakeQuota
	lc     *fakeLifecycle
	lock   *hookLock
	events []string
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	e := &testEnv{s: s, ctx: ctx, q: newFakeQuota(s), lc: &fakeLifecycle{}, lock: &hookLock{}}
	e.d = Deps{
		Store:     s,
		Clock:     portstest.NewFakeClock(time.Now().UnixMilli()),
		Deadlines: &health.DeadlineCache{},
		Lock:      e.lock,
		Emit:      func(ev string, _ map[string]any) { e.events = append(e.events, ev) },
		Lifecycle: e.lc,
		Quota:     e.q,
	}
	return e
}

func (e *testEnv) bot(t *testing.T) db.Bot {
	t.Helper()
	b, err := ResponderBot(e.ctx, e.s)
	if err != nil || b == nil {
		t.Fatalf("responder bot: %v %v", b, err)
	}
	return *b
}

func (e *testEnv) row(t *testing.T) *store.RoleRow {
	t.Helper()
	r, err := store.GetRole(e.ctx, e.s, store.RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func sp(s string) *string { return &s }

func win(used float64, reset string) *quota.Window {
	return &quota.Window{UsedPct: used, ResetsAt: sp(reset)}
}

func available() quota.Quota {
	return quota.Quota{FiveHour: win(10, "2999-01-01T05:00:00Z"), SevenDay: win(20, "2999-01-01T05:00:00Z"), Fable: win(10, "2999-01-01T05:00:00Z"),
		UpdatedAt: db.Now(), Source: "test", Host: "local"}
}

func blocked() quota.Quota {
	return quota.Quota{LimitHit: &quota.LimitHit{Message: "You've hit your limit", Until: sp("2999-01-01T05:00:00Z"), At: db.Now()},
		UpdatedAt: db.Now(), Source: "test", Host: "local"}
}

func TestEveryEntryPointRefusesAMissingDependencyWithoutSideEffects(t *testing.T) {
	e := newEnv(t)
	var typedNil *fakeLifecycle
	broken := []Deps{{}, e.d, e.d, e.d}
	broken[1].Lifecycle = typedNil
	broken[2].Emit = nil
	broken[3].Store = nil
	for i, d := range broken {
		if err := Start(e.ctx, d, nil); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d Start: %v", i, err)
		}
		if err := StartRequested(e.ctx, d); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d StartRequested: %v", i, err)
		}
		if err := Stop(e.ctx, d); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d Stop: %v", i, err)
		}
		if err := WatchdogTick(e.ctx, d); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d WatchdogTick: %v", i, err)
		}
	}
	noQuota := e.d
	noQuota.Quota = nil
	if err := WatchdogTick(e.ctx, noQuota); !errors.Is(err, ErrUnwired) {
		t.Fatalf("watchdog without quota: %v", err)
	}
	if r, err := QuotaState(e.ctx, noQuota, e.bot(t)); !errors.Is(err, ErrUnwired) || r.Kind != QuotaUnknown {
		t.Fatalf("quota without source: %v %v", r, err)
	}
	if _, err := StatusJSON(e.ctx, Deps{}); !errors.Is(err, ErrUnwired) {
		t.Fatalf("status: %v", err)
	}
	if len(e.lc.starts)+len(e.lc.stops) != 0 || e.row(t).DesiredRunning != 0 {
		t.Fatalf("an unwired call must not touch anything: %+v desired=%d", e.lc, e.row(t).DesiredRunning)
	}
}

func TestTheNearestResetIsPickedByInstantAcrossPrecisions(t *testing.T) {
	e := newEnv(t)
	bot := e.bot(t)
	q := available()
	q.FiveHour = win(99, "2999-01-01T05:00:00.500Z")
	q.SevenDay = win(99, "2999-01-01T05:00:00Z")
	e.q.readings["claude:cc0"] = q
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaBlocked || r.ResetAt == nil || *r.ResetAt != "2999-01-01T05:00:00Z" {
		t.Fatalf("windows: %+v", r)
	}
	q = available()
	q.FiveHour = win(10, "2999-01-01T05:00:00.500Z")
	q.SevenDay = win(10, "2999-01-01T05:00:00Z")
	q.Fable = nil
	q.LimitHit = &quota.LimitHit{Message: "You've hit your limit", At: db.Now()}
	e.q.readings["claude:cc0"] = q
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaBlocked || r.ResetAt == nil || *r.ResetAt != "2999-01-01T05:00:00Z" {
		t.Fatalf("hit without until: %+v", r)
	}
}

func TestTheQuotaKeyFollowsTheIdentityTableNotAGuess(t *testing.T) {
	e := newEnv(t)
	e.q.bases["cc0"] = "claude"
	e.q.readings["claude"] = blocked()
	if r := QuotaStateOf(e.ctx, e.s, e.q, e.bot(t)); r.Kind != QuotaBlocked {
		t.Fatalf("cc0 要讀得到自己的額度：%+v", r)
	}
	exec(t, e.ctx, e.s, "UPDATE bots SET identity='cc2' WHERE id='resp'")
	if r := QuotaStateOf(e.ctx, e.s, e.q, e.bot(t)); r.Kind != QuotaUnknown {
		t.Fatalf("沒有自己的讀數就是不知道：%+v", r)
	}
	e.q.readings["claude:cc2"] = available()
	if r := QuotaStateOf(e.ctx, e.s, e.q, e.bot(t)); r.Kind != QuotaAvailable {
		t.Fatalf("cc2 自己的讀數：%+v", r)
	}
}

func TestAnOldOrCacheRestoredReadingCannotDeclareTheAccountAvailable(t *testing.T) {
	e := newEnv(t)
	bot := e.bot(t)
	old := available()
	old.UpdatedAt = time.Now().Add(-3 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	e.q.readings["claude:cc0"] = old
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaUnknown {
		t.Fatalf("三小時前的讀數不是證據：%+v", r)
	}
	e.q.readings["claude:cc0"] = available()
	e.q.stale["claude:cc0"] = true
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaUnknown {
		t.Fatalf("開機回填的快取不是證據：%+v", r)
	}
	e.q.stale = map[string]bool{}
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaAvailable {
		t.Fatalf("新鮮的讀數照舊可用：%+v", r)
	}
}

func TestAFableHitDoesNotBlockAResponderRunningOpus(t *testing.T) {
	e := newEnv(t)
	exec(t, e.ctx, e.s, "UPDATE bots SET model='opus' WHERE id='resp'")
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run-r','resp','running','idle',?)", db.Now())
	q := available()
	q.LimitHit = &quota.LimitHit{Message: "You've reached your Fable limit.", Until: sp("2999-01-01T05:00:00Z"), At: db.Now(), Bucket: sp("fable")}
	e.q.readings["claude:cc0"] = q
	bot := e.bot(t)
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaAvailable {
		t.Fatalf("Fable 桶不管跑 opus 的協調者：%+v", r)
	}
	exec(t, e.ctx, e.s, "UPDATE runs SET runtime_model='fable' WHERE id='run-r'")
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaBlocked {
		t.Fatalf("實際在跑 fable 就是它的撞限：%+v", r)
	}
}

func TestAnAuthoritativeCodexWeekOnlyReadingIsComplete(t *testing.T) {
	now := time.Date(2026, 10, 12, 13, 55, 0, 0, time.UTC)
	q := available()
	q.UpdatedAt = "2026-10-12T13:55:00Z"
	q.FiveHour = nil
	q.Source = "codex-app-server"
	if !SharedWindowReadingsComplete(&q, now, false) {
		t.Fatal("codex app-server 只有週窗也算完整")
	}
	q.SevenDay = nil
	if SharedWindowReadingsComplete(&q, now, false) {
		t.Fatal("空的權威回應是不知道")
	}
	q = available()
	q.UpdatedAt = "2026-10-12T13:55:00Z"
	q.FiveHour = nil
	for _, src := range []string{"codex-statusline", "claude-usage", "statusline", "grok-usage", "agy-usage"} {
		q.Source = src
		if SharedWindowReadingsComplete(&q, now, false) {
			t.Fatalf("%s：不完整的讀數不能當完整帳號", src)
		}
	}
	if !SharedWindowReadingsComplete(&q, now, true) {
		t.Fatal("沒有 5h 窗的帳號只有週窗也算完整")
	}
	q.SevenDay = nil
	if SharedWindowReadingsComplete(&q, now, true) {
		t.Fatal("沒有 5h 窗、週窗也沒有：不知道")
	}
}

func TestANoFiveHourAccountWithOnlyAWeeklyReadingIsAvailable(t *testing.T) {
	e := newEnv(t)
	bot := e.bot(t)
	q := available()
	q.FiveHour = nil
	e.q.readings["claude:cc0"] = q
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaUnknown {
		t.Fatalf("沒有標記也沒有 5h 讀數：%+v", r)
	}
	e.q.exempt = map[string]bool{"claude:cc0": true}
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaAvailable {
		t.Fatalf("標記沒有 5h 窗的帳號只有週窗讀數也算可用：%+v", r)
	}
}

func TestEmptyOrPartialReadingsAreUnknownNotAvailable(t *testing.T) {
	e := newEnv(t)
	bot := e.bot(t)
	empty := available()
	empty.FiveHour, empty.SevenDay, empty.Fable = nil, nil, nil
	partial := available()
	partial.SevenDay = nil
	partialBad := available()
	partialBad.SevenDay = nil
	partialBad.FiveHour = win(100, "2999-01-01T05:00:00Z")
	for _, c := range []struct {
		name string
		q    quota.Quota
		want QuotaKind
	}{
		{"有一列但一格讀數都沒有", empty, QuotaUnknown},
		{"只有 5 小時那格", partial, QuotaUnknown},
		{"有的那格已經見底就是見底", partialBad, QuotaBlocked},
		{"完整", available(), QuotaAvailable},
	} {
		e.q.readings["claude:cc0"] = c.q
		if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != c.want {
			t.Fatalf("%s：%+v", c.name, r)
		}
	}
}

func TestAnUnresolvableHostIsUnknownNotTheLocalAccountsReading(t *testing.T) {
	e := newEnv(t)
	e.q.readings["claude:cc0"] = blocked()
	e.q.readings["claude"] = blocked()
	exec(t, e.ctx, e.s, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p-remote','/srv','remote','box-a',?)", db.Now())
	exec(t, e.ctx, e.s, "UPDATE bots SET project_id='p-remote' WHERE id='resp'")
	bot := e.bot(t)
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaUnknown {
		t.Fatalf("遠端的協調者不借本機的讀數：%+v", r)
	}
	exec(t, e.ctx, e.s, "UPDATE projects SET host='' WHERE id='p-remote'")
	if r := QuotaStateOf(e.ctx, e.s, e.q, bot); r.Kind != QuotaUnknown {
		t.Fatalf("主機不確定就是不知道：%+v", r)
	}
}

func TestAResponderWaitingOnAnUnknownQuotaIsRestartedWhenItsRetryIsDue(t *testing.T) {
	e := newEnv(t)
	e.lc.startErr = errors.New("herdr down")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.SetRoleDesiredRunning(e.ctx, e.s, store.RoleResponder, true))
	must(store.SetRoleStatus(e.ctx, e.s, store.RoleResponder, "waiting_quota", sp("撞限"), nil))
	must(store.SetRoleNotifyNext(e.ctx, e.s, store.RoleResponder, sp("2999-01-01T00:00:00Z")))
	must(WatchdogTick(e.ctx, e.d))
	if r := e.row(t); r.WatchdogAttempts != 0 || r.WatchdogNextAt != nil {
		t.Fatalf("時間沒到就不管它：%d %v", r.WatchdogAttempts, r.WatchdogNextAt)
	}
	must(store.SetRoleNotifyNext(e.ctx, e.s, store.RoleResponder, sp("2020-01-01T00:00:00Z")))
	must(WatchdogTick(e.ctx, e.d))
	if e.row(t).WatchdogNextAt == nil {
		t.Fatal("排下一次嘗試")
	}
	must(store.SetRoleWatchdog(e.ctx, e.s, store.RoleResponder, 0, sp("2020-01-01T00:00:00Z"), nil))
	must(WatchdogTick(e.ctx, e.d))
	if r := e.row(t); r.WatchdogAttempts != 1 || r.WatchdogLastError == nil {
		t.Fatalf("Unknown＋到期要試一次：%d %v", r.WatchdogAttempts, r.WatchdogLastError)
	}
	must(store.SetRoleWatchdog(e.ctx, e.s, store.RoleResponder, 0, nil, nil))
	e.q.readings["claude:cc0"] = blocked()
	must(WatchdogTick(e.ctx, e.d))
	if r := e.row(t); r.WatchdogAttempts != 0 || r.WatchdogNextAt != nil {
		t.Fatalf("有可信證據說被擋就別開：%d %v", r.WatchdogAttempts, r.WatchdogNextAt)
	}
}

func TestAStopThatLandsWhileTheWatchdogWaitsForTheLockIsNotOverridden(t *testing.T) {
	e := newEnv(t)
	if err := store.SetRoleDesiredRunning(e.ctx, e.s, store.RoleResponder, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleWatchdog(e.ctx, e.s, store.RoleResponder, 0, sp("2020-01-01T00:00:00Z"), nil); err != nil {
		t.Fatal(err)
	}
	e.lock.before = func() {
		if err := store.SetRoleDesiredRunning(e.ctx, e.s, store.RoleResponder, false); err != nil {
			t.Error(err)
		}
	}
	if err := WatchdogTick(e.ctx, e.d); err != nil {
		t.Fatal(err)
	}
	r := e.row(t)
	if r.DesiredRunning != 0 || r.WatchdogAttempts != 0 || r.WatchdogLastError != nil {
		t.Fatalf("使用者的 stop 不可以被看門狗蓋掉：desired=%d attempts=%d err=%v", r.DesiredRunning, r.WatchdogAttempts, r.WatchdogLastError)
	}
	if len(e.lc.starts) != 0 {
		t.Fatalf("不可以把它啟動起來：%v", e.lc.starts)
	}
}

func TestTheWatchdogGivesUpAfterTheLastFailedStartAndSaysSoOnce(t *testing.T) {
	e := newEnv(t)
	e.lc.startErr = errors.New("boom")
	if err := store.SetRoleDesiredRunning(e.ctx, e.s, store.RoleResponder, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleWatchdog(e.ctx, e.s, store.RoleResponder, health.MaxAttempts-1, sp("2020-01-01T00:00:00Z"), nil); err != nil {
		t.Fatal(err)
	}
	if err := WatchdogTick(e.ctx, e.d); err != nil {
		t.Fatal(err)
	}
	r := e.row(t)
	if r.WatchdogAttempts != health.MaxAttempts || r.WatchdogNextAt != nil || r.WatchdogGaveUpAt == nil {
		t.Fatalf("最後一次失敗要放棄：%d %v %v", r.WatchdogAttempts, r.WatchdogNextAt, r.WatchdogGaveUpAt)
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='responder_watchdog_gave_up'"); n != 1 {
		t.Fatalf("放棄要說一次：%d", n)
	}
	if err := WatchdogTick(e.ctx, e.d); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='responder_watchdog_gave_up'"); n != 1 {
		t.Fatalf("下一拍不再重複：%d", n)
	}
}

func TestADeletedResponderBotIsReportedOnceAndItsEventsStay(t *testing.T) {
	e := newEnv(t)
	exec(t, e.ctx, e.s, "UPDATE bots SET deleted_at=? WHERE id='resp'", db.Now())
	for range 2 {
		if err := WatchdogTick(e.ctx, e.d); err != nil {
			t.Fatal(err)
		}
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='responder_bot_missing' AND event_key LIKE 'responder_bot_missing:resp:%'"); n != 1 {
		t.Fatalf("同一小時只說一次：%d", n)
	}
	if r := e.row(t); r.StatusDetail == nil || r.BotID == nil {
		t.Fatalf("狀態要寫清楚、登記留著：%+v", r)
	}
	out, err := StatusJSON(e.ctx, e.d)
	if err != nil || out["status"] != "missing" || out["bot_present"] != false {
		t.Fatalf("status: %v %v", out, err)
	}
}

func TestStartBringsTheBotUpGreetsItAndWakesTheController(t *testing.T) {
	e := newEnv(t)
	if err := StartRequested(e.ctx, e.d); err != nil {
		t.Fatal(err)
	}
	if e.row(t).DesiredRunning != 1 || len(e.lc.starts) != 1 || len(e.lc.prompts) != 1 || e.lc.prompts[0] != "resp:"+bootstrapRequestID {
		t.Fatalf("start：%+v desired=%d", e.lc, e.row(t).DesiredRunning)
	}
	if len(e.lc.spawned) != 1 || len(e.events) != 1 || e.events[0] != "supervisor_changed" {
		t.Fatalf("巡檢已設定時要喚醒 controller 並通知：%+v %v", e.lc.spawned, e.events)
	}
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run-r','resp','running','idle',?)", db.Now())
	if err := Start(e.ctx, e.d, nil); err != nil || len(e.lc.starts) != 1 {
		t.Fatalf("已經在跑就不再 start_bot：%v %v", err, e.lc.starts)
	}
	if err := Stop(e.ctx, e.d); err != nil || e.row(t).DesiredRunning != 0 || len(e.lc.stops) != 1 {
		t.Fatalf("stop：%v %+v", err, e.lc)
	}
}

func TestAStartWithoutAResponderIsAConflictAndWritesNothing(t *testing.T) {
	s, ctx := flowStore(t)
	e := &testEnv{lc: &fakeLifecycle{}}
	d := Deps{Store: s, Emit: func(string, map[string]any) {}, Lifecycle: e.lc}
	for _, err := range []error{StartRequested(ctx, d), Stop(ctx, d)} {
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "responder_not_configured" {
			t.Fatalf("要是 409 responder_not_configured：%v", err)
		}
	}
	r, _ := store.GetRole(ctx, s, store.RoleResponder)
	if r.DesiredRunning != 0 || len(e.lc.starts)+len(e.lc.stops) != 0 {
		t.Fatal("沒設定就什麼都不寫")
	}
}

func TestAResponderStartOverAStoppingRunIsAConflict(t *testing.T) {
	e := newEnv(t)
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,herdr_session,pane_id,started_at) VALUES ('run-r','resp','stopping','idle','test','pane-r',?)", db.Now())
	err := Start(e.ctx, e.d, nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "run_stopping" || lc.Body["retryable"] != true {
		t.Fatalf("要是 409 run_stopping：%v", err)
	}
	if len(e.lc.starts)+len(e.lc.prompts) != 0 {
		t.Fatalf("停止中不送任何東西：%+v", e.lc)
	}
}

func TestTheStatusReportsTheRunningModelNextToTheConfiguredOne(t *testing.T) {
	e := newEnv(t)
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,runtime_model,runtime_effort,started_at) VALUES ('run-r','resp','running','idle','opus','medium',?)", db.Now())
	out, err := StatusJSON(e.ctx, e.d)
	if err != nil {
		t.Fatal(err)
	}
	rt := out["runtime"].(map[string]any)
	if out["model"] != "opus" || out["effort"] != "high" || rt["model"] != "opus" || rt["effort"] != "medium" {
		t.Fatalf("設定值與實際值：%v", out)
	}
	if out["status"] != "idle" || out["configured"] != true || out["unavailable_reason"] != nil {
		t.Fatalf("status：%v", out)
	}
	if err := store.SetRoleStatus(e.ctx, e.s, store.RoleResponder, "needs_login", sp("x"), nil); err != nil {
		t.Fatal(err)
	}
	if out, _ := StatusJSON(e.ctx, e.d); out["status"] != "needs_login" || out["unavailable_reason"] != health.ReasonNeedsLogin {
		t.Fatalf("needs_login：%v", out)
	}
}

func TestAnAckOfAnAlreadyHandledEventSaysSoAndAnUnknownIDIsNotFound(t *testing.T) {
	s, ctx := flowStore(t)
	id := pushEvent(t, ctx, s, "approval:A9:requested", "approval_requested", map[string]any{})
	if _, err := health.Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	if out, err := store.AckRole(ctx, s, id, store.RoleResponder, true); err != nil || out.Kind != store.AckAcked {
		t.Fatalf("first ack: %v %v", out, err)
	}
	if out, err := store.AckRole(ctx, s, id, store.RoleResponder, true); err != nil || out.Kind != store.AckAlreadyHandled {
		t.Fatalf("second ack: %v %v", out, err)
	}
	if out, err := store.AckRole(ctx, s, "no-such-event", store.RoleResponder, true); err != nil || out.Kind != store.AckNotFound {
		t.Fatalf("unknown id: %v %v", out, err)
	}
}

func TestPatrolAcksACoordinationEventOnlyWhileNoResponderIsSetUp(t *testing.T) {
	s, ctx := flowStore(t)
	first := pushEvent(t, ctx, s, "approval:A1:requested", "approval_requested", map[string]any{})
	second := pushEvent(t, ctx, s, "approval:A2:requested", "approval_requested", map[string]any{})
	if _, err := health.Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	if out, err := store.AckRole(ctx, s, first, store.RolePatrol, false); err != nil || out.Kind != store.AckAcked {
		t.Fatalf("協調者未建立時巡檢可以結協調事件：%v %v", out, err)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE id=? AND state='handled' AND acked_by='patrol'", first); n != 1 {
		t.Fatalf("結案者要記成巡檢：%d", n)
	}
	out, err := store.AckRole(ctx, s, second, store.RolePatrol, true)
	if err != nil || out.Kind != store.AckClaimedByOther || out.Owner != "responder" {
		t.Fatalf("協調者建立後就是別人的：%v %v", out, err)
	}
}
