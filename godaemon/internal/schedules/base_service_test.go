package schedules

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fromBaseSeed = baseSeed + `
UPDATE projects SET host = 'local' WHERE id = 'p1';
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('cx','p1','cx','codex','tcx','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('cx2','p1','cx2','codex','tcx2','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('cx3','p1','cx3','codex','tcx3','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('ag','p1','ag','agy','tag','2026-01-01T00:00:00.000Z','scheduler');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('cl','p1','cl','claude','tcl','2026-01-01T00:00:00.000Z','scheduler');`

type lifeCall struct {
	restart bool
	bot     string
	opts    ports.StartOpts
}

type fakeLife struct {
	store    *db.CoreStore
	mu       sync.Mutex
	calls    []lifeCall
	err      error
	session  string
	runState string
	endNew   bool
	entered  chan struct{}
	gate     chan struct{}
	afterRun func()
}

func (l *fakeLife) start(ctx context.Context, restart bool, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	l.mu.Lock()
	l.calls = append(l.calls, lifeCall{restart: restart, bot: string(bot), opts: opts})
	l.mu.Unlock()
	if l.entered != nil {
		l.entered <- struct{}{}
	}
	if l.gate != nil {
		<-l.gate
	}
	if l.err != nil {
		return "", l.err
	}
	id := start.ForkRunID(ctx)
	defer func() {
		if l.afterRun != nil {
			l.afterRun()
		}
	}()
	state := l.runState
	if state == "" {
		state = "running"
	}
	var sid any
	if l.session != "" {
		sid = l.session
	}
	err := l.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "UPDATE runs SET state = 'stopped', ended_at = ? WHERE bot_id = ? AND ended_at IS NULL", db.Now(), string(bot)); err != nil {
			return err
		}
		var ended any
		if l.endNew {
			ended = db.Now()
		}
		_, err := q.ExecContext(ctx, "INSERT INTO runs (id, bot_id, state, native_session_id, started_at, ended_at) VALUES (?,?,?,?,?,?)", id, string(bot), state, sid, db.Now(), ended)
		return err
	})
	return ports.RunID(id), err
}

func (l *fakeLife) StartBotWith(ctx context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	return l.start(ctx, false, bot, opts)
}

func (l *fakeLife) RestartBotWith(ctx context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	return l.start(ctx, true, bot, opts)
}

func (l *fakeLife) Calls() []lifeCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]lifeCall(nil), l.calls...)
}

type fakeAgy struct{}

func (fakeAgy) CloneRegistered(_ context.Context, _ agycopy.Owner, src string, _ *string) (string, func(), error) {
	return "copy-of-" + src, func() {}, nil
}

func (fakeAgy) SweepCopies(context.Context, *string) (int, error) { return 0, nil }

func (fakeAgy) PromptRelayedQueueable(context.Context, ports.BotID, string, string, *string, ports.QueueClass) (ports.PromptOut, error) {
	return ports.PromptOut{}, ports.NewLcConflict("unused", nil)
}

func (fakeAgy) BindAgySession(context.Context, db.Run, string) error { return nil }

type baseEnv struct {
	t     *testing.T
	b     *BaseService
	r     *Runner
	api   *API
	store *db.CoreStore
	h     *fakeHost
	life  *fakeLife
}

func newBaseEnv(t *testing.T) *baseEnv {
	t.Helper()
	r, store, h := newRunner(t, fromBaseSeed)
	life := &fakeLife{store: store}
	b := NewBaseService(store, life, AgyBase{Copies: fakeAgy{}, Prompts: fakeAgy{}, Sessions: fakeAgy{}})
	b.timeout = 0
	b.wait = func(context.Context, time.Duration) bool {
		t.Fatal("unexpected poll wait")
		return false
	}
	b.Attach(r)
	a := NewAPI(store, r, h)
	a.SetBase(b)
	return &baseEnv{t: t, b: b, r: r, api: a, store: store, h: h, life: life}
}

func (e *baseEnv) endedSession(bot, sid string, transcript *string) {
	e.t.Helper()
	exec(e.t, e.store, "INSERT INTO runs (id, bot_id, state, native_session_id, transcript_path, started_at, ended_at) VALUES (?,?,'stopped',?,?,?,?)",
		db.NewULID(), bot, sid, transcript, "2026-09-14T00:00:00.000Z", "2026-09-14T00:01:00.000Z")
}

func (e *baseEnv) activeRun(bot string) string {
	e.t.Helper()
	id := db.NewULID()
	exec(e.t, e.store, "INSERT INTO runs (id, bot_id, state, started_at) VALUES (?,?,'running',?)", id, bot, db.Now())
	return id
}

func (e *baseEnv) lock(bot string) map[string]any {
	e.t.Helper()
	v, err := e.b.Lock(context.Background(), bot, "user")
	if err != nil {
		e.t.Fatalf("lock %s: %d %v", bot, err.Status, err.Body)
	}
	return v
}

func (e *baseEnv) snap(bot string) *Snapshot {
	e.t.Helper()
	s, err := e.b.snapshot(context.Background(), bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *baseEnv) fromBaseSchedule(bot string, retry int64) *Schedule {
	e.t.Helper()
	s := seedSchedule(e.t, e.store, "s-"+bot)
	exec(e.t, e.store, "UPDATE schedules SET bot_id = ?, from_base = 1, retry_count = ?, retry_deadline_mins = 10080 WHERE id = ?", bot, retry, s.ID)
	return getSched(e.t, e.store, s.ID)
}

func (e *baseEnv) pending(s *Schedule) string {
	e.t.Helper()
	return seedOccurrenceAt(e.t, e.store, s, "o-"+s.ID, db.Now()).ID
}

func (e *baseEnv) dispatch(occ string) bool {
	e.t.Helper()
	ok, err := e.b.DispatchOnce(context.Background(), occ)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *baseEnv) statusErr(occ string) (string, string) {
	e.t.Helper()
	return occStatus(e.t, e.store, occ), scalarStr(e.t, e.store, "SELECT COALESCE(error,'') FROM schedule_occurrences WHERE id = ?", occ)
}

func (e *baseEnv) events(kind string) int {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	n := 0
	for _, k := range e.h.events {
		if k == kind {
			n++
		}
	}
	return n
}

func wantReason(t *testing.T, e *apierr.Error, status int, reason string) {
	t.Helper()
	if e == nil || e.Status != status || e.Body["reason"] != reason {
		t.Fatalf("want %d %s, got %+v", status, reason, e)
	}
}

func TestBaseLockQueryAndClearRoundTrip(t *testing.T) {
	e := newBaseEnv(t)
	ctx := context.Background()
	if v, err := e.b.Status(ctx, "cx"); err != nil || v["locked"] != false || v["build"] != nil {
		t.Fatalf("status before lock = %v %v", v, err)
	}
	_, err := e.b.Lock(ctx, "cx", "user")
	wantReason(t, err, http.StatusConflict, "base_snapshot_no_session")
	e.endedSession("cx", "sid-1", nil)
	locked := e.lock("cx")
	if locked["locked"] != true || locked["session_id"] != "sid-1" || locked["locked_by"] != "user" {
		t.Fatalf("locked = %v", locked)
	}
	if at, _ := locked["locked_at"].(string); at == "" {
		t.Fatalf("locked_at = %v", locked["locked_at"])
	}
	e.endedSession("cx", "sid-2", nil)
	if got := e.lock("cx")["session_id"]; got != "sid-2" {
		t.Fatalf("再鎖一次要換成目前的 session，得到 %v", got)
	}
	if v, err := e.b.Clear(ctx, "cx"); err != nil || v["locked"] != false {
		t.Fatalf("clear = %v %v", v, err)
	}
	if v, _ := e.b.Status(ctx, "cx"); v["locked"] != false {
		t.Fatalf("status after clear = %v", v)
	}
}

func TestOnlyCodexAndAgyBotsCanLockAndAgyLocksTheCopy(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cl", "sid-1", nil)
	_, err := e.b.Lock(context.Background(), "cl", "user")
	wantReason(t, err, http.StatusBadRequest, "base_snapshot_unsupported_kind")
	if err.Body["bot_id"] != "cl" {
		t.Fatalf("body = %v", err.Body)
	}
	e.endedSession("ag", "conv-1", nil)
	if _, err := e.b.Lock(context.Background(), "ag", "user"); err != nil {
		t.Fatal(err)
	}
	if s := e.snap("ag"); s == nil || s.SessionID != "copy-of-conv-1" {
		t.Fatalf("agy 要鎖複本、不鎖原對話，得到 %+v", s)
	}
}

func TestBaseRoutesOnAMissingOrDeletedBotAreNotFound(t *testing.T) {
	e := newBaseEnv(t)
	exec(t, e.store, "UPDATE bots SET deleted_at = ? WHERE id = 'cx2'", db.Now())
	ctx := context.Background()
	for _, bot := range []string{"nope", "cx2"} {
		_, e1 := e.b.Status(ctx, bot)
		_, e2 := e.b.Lock(ctx, bot, "user")
		_, e3 := e.b.Clear(ctx, bot)
		_, e4 := e.b.Build(ctx, bot)
		for i, err := range []*apierr.Error{e1, e2, e3, e4} {
			if err == nil || err.Status != http.StatusNotFound {
				t.Fatalf("%s route %d = %+v, want 404", bot, i, err)
			}
		}
	}
}

func TestLockTrimsABlankTranscriptPathToNull(t *testing.T) {
	e := newBaseEnv(t)
	blank := "  "
	e.endedSession("cx", "sid-1", &blank)
	e.lock("cx")
	if s := e.snap("cx"); s.TranscriptPath != nil {
		t.Fatalf("transcript_path = %q", *s.TranscriptPath)
	}
}

func TestTurningOnFromBaseBuildsTheMissingBase(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-live", nil)
	in := dailyInput("每日", "cx", "crid-1")
	in.FromBase = true
	mustCreate(t, e.api, in)
	s := e.snap("cx")
	if s == nil || s.SessionID != "sid-live" || s.LockedBy != "schedule" {
		t.Fatalf("snapshot = %+v", s)
	}
	if len(e.life.Calls()) != 0 {
		t.Fatalf("已有 session 不該啟動 bot：%v", e.life.Calls())
	}

	e.life.session = "sid-born"
	in = dailyInput("每日", "cx2", "crid-2")
	in.FromBase = true
	mustCreate(t, e.api, in)
	if s := e.snap("cx2"); s == nil || s.SessionID != "sid-born" {
		t.Fatalf("沒有 session 就啟動 bot 取得再鎖：%+v", s)
	}
	calls := e.life.Calls()
	if len(calls) != 1 || calls[0].restart || calls[0].bot != "cx2" || calls[0].opts.ForkSession != nil {
		t.Fatalf("start calls = %+v", calls)
	}

	e.life.session = ""
	in = dailyInput("每日", "cx3", "crid-3")
	in.FromBase = true
	mustCreate(t, e.api, in)
	state, msg, ok := e.b.tracker.State("cx3")
	if !ok || state != "failed" || msg == nil || !strings.Contains(*msg, "等不到 bot 回報對話 session") || !strings.Contains(*msg, "cx3") {
		t.Fatalf("build state = %v %v %v", state, msg, ok)
	}
	if e.snap("cx3") != nil {
		t.Fatal("失敗時不能留下基準")
	}
	if v, _ := e.b.Status(context.Background(), "cx3"); v["build"].(map[string]any)["state"] != "failed" || v["build"].(map[string]any)["message"] != *msg {
		t.Fatalf("status build = %v", v["build"])
	}
	if got := e.events("base_snapshot_progress"); got != 6 {
		t.Fatalf("progress events = %d, want building/ready ×2 + building/failed", got)
	}
}

func TestSavingDoesNotWaitForTheBaseBuild(t *testing.T) {
	e := newBaseEnv(t)
	e.h.deferSpawn = true
	e.endedSession("cx", "sid-1", nil)
	in := dailyInput("每日", "cx", "crid-1")
	in.FromBase = true
	mustCreate(t, e.api, in)
	if e.snap("cx") != nil {
		t.Fatal("儲存時不同步建立基準")
	}
	if state, _, _ := e.b.tracker.State("cx"); state != "building" {
		t.Fatalf("排進背景的當下就要算建立中，得到 %q", state)
	}
	if v, err := e.b.Status(context.Background(), "cx"); err != nil || v["locked"] != false {
		t.Fatalf("status = %v %v", v, err)
	} else if b, _ := v["build"].(map[string]any); b == nil || b["state"] != "building" || b["message"] != nil {
		t.Fatalf("build = %v", v["build"])
	}
	if len(e.h.deferred) != 1 {
		t.Fatalf("deferred = %d", len(e.h.deferred))
	}
	e.h.deferred[0](context.Background())
	if e.snap("cx") == nil {
		t.Fatal("背景建立後要有基準")
	}
	if _, _, ok := e.b.tracker.State("cx"); ok {
		t.Fatal("建立完成後不再是建立中")
	}
}

func TestPatchAndRebindOntoACodexBotBuildTheBaseAndRefuseClaude(t *testing.T) {
	e := newBaseEnv(t)
	ctx := context.Background()
	e.endedSession("cx", "sid-1", nil)
	s := mustCreate(t, e.api, dailyInput("每日", "cx", "crid-1"))
	on := true
	if _, err := e.api.Patch(ctx, s.ID, PatchInput{FromBase: &on}); err != nil {
		t.Fatalf("patch: %+v", err)
	}
	if e.snap("cx") == nil {
		t.Fatal("打開 from_base 要建立基準")
	}
	e.endedSession("cx2", "sid-2", nil)
	if _, err := e.api.Rebind(ctx, "p1", []string{s.ID}, "cx2"); err != nil {
		t.Fatalf("rebind: %+v", err)
	}
	if e.snap("cx2") == nil {
		t.Fatal("改綁 from_base 排程要替新 bot 建立基準")
	}
	_, err := e.api.Rebind(ctx, "p1", []string{s.ID}, "cl")
	wantReason(t, err, http.StatusBadRequest, "base_snapshot_unsupported_kind")
	cl := "cl"
	_, err = e.api.Patch(ctx, s.ID, PatchInput{BotID: &cl})
	wantReason(t, err, http.StatusBadRequest, "base_snapshot_unsupported_kind")
	if got := getSched(t, e.store, s.ID).BotID; got != "cx2" {
		t.Fatalf("被拒的改綁不能留下改動：bot = %s", got)
	}
}

func TestFromBaseNeedsACodexOrAgyBotToTurnOn(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-1", nil)
	e.lock("cx")
	in := dailyInput("每日", "cx", "crid-1")
	in.FromBase = true
	if s := mustCreate(t, e.api, in); s.FromBase != 1 {
		t.Fatalf("from_base = %d", s.FromBase)
	}
	in = dailyInput("每日", "cl", "crid-2")
	in.FromBase = true
	_, err := e.api.Create(context.Background(), "p1", in)
	wantReason(t, err, http.StatusBadRequest, "base_snapshot_unsupported_kind")
}

func TestTheRunnerForksTheBaseBeforeSending(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	run1 := e.activeRun("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if !e.dispatch(occ) {
		t.Fatal("fork 重啟後要綁成 turn")
	}
	calls := e.life.Calls()
	if len(calls) != 1 || !calls[0].restart || !calls[0].opts.RequireIdle {
		t.Fatalf("calls = %+v", calls)
	}
	o := calls[0].opts
	if o.ForkSession == nil || *o.ForkSession != "sid-base" || o.ForkSourceBot == nil || *o.ForkSourceBot != "cx" {
		t.Fatalf("fork opts = %+v", o)
	}
	run2 := scalarStr(t, e.store, "SELECT id FROM runs WHERE bot_id = 'cx' AND ended_at IS NULL")
	if run2 == run1 {
		t.Fatal("要是新的 run")
	}
	got := getOcc(t, e.store, occ)
	if got.Status != "queued" || got.TurnID == nil || got.FirstStartedAt == nil {
		t.Fatalf("occurrence = %+v", got)
	}
	if s := e.snap("cx"); s.SessionID != "sid-base" {
		t.Fatalf("基準本身不被改動：%+v", s)
	}
}

func TestAStoppedBotIsStartedFromTheBaseWithoutRequireIdle(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if !e.dispatch(occ) {
		t.Fatal("要綁成 turn")
	}
	calls := e.life.Calls()
	if len(calls) != 1 || calls[0].restart || calls[0].opts.RequireIdle || calls[0].opts.ForkSession == nil || *calls[0].opts.ForkSession != "sid-base" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestABusyBotWaitsForItsBaseForkAndIsNotRestarted(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	e.activeRun("cx")
	exec(t, e.store, "INSERT INTO conversations (id, bot_id, created_at) VALUES ('c-cx','cx',?)", db.Now())
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t-busy','c-cx','web','in_flight','pending',?)", db.Now())
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if e.dispatch(occ) {
		t.Fatal("忙碌時不綁")
	}
	if len(e.life.Calls()) != 0 {
		t.Fatal("忙碌時不重啟")
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "bot_busy" {
		t.Fatalf("occurrence = %+v", o)
	}
}

func TestADueOccurrenceWaitsWhileBuildingAndFailsOnlyInsideTheBuildCooldown(t *testing.T) {
	e := newBaseEnv(t)
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	e.b.tracker.Begin("cx")
	if e.dispatch(occ) {
		t.Fatal("建立中不綁")
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "base_building" {
		t.Fatalf("製作中就延後，不失敗：%+v", o)
	}
	if len(e.life.Calls()) != 0 || e.events("base_snapshot_progress") != 0 {
		t.Fatal("製作中不另開一份")
	}
	e.b.tracker.End("cx")
	e.b.tracker.Fail("cx", "等不到")
	if e.dispatch(occ) {
		t.Fatal("冷卻中不綁")
	}
	status, errText := e.statusErr(occ)
	if status != "failed" || !strings.HasPrefix(errText, "base_snapshot_create_failed") || !strings.Contains(errText, "等不到") {
		t.Fatalf("冷卻中失敗要講清楚：%s %s", status, errText)
	}
	if state, _, _ := e.b.tracker.State("cx"); state != "failed" {
		t.Fatalf("冷卻中不重建：%s", state)
	}
}

func TestAFailedBuildIsRetriedOnDemandOnlyAfterTheCooldown(t *testing.T) {
	e := newBaseEnv(t)
	e.h.deferSpawn = true
	clock := time.Now()
	e.b.tracker.now = func() time.Time { return clock }
	e.b.tracker.Fail("cx", "等不到")
	clock = clock.Add(11 * time.Minute)
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if e.dispatch(occ) {
		t.Fatal("沒有基準不綁")
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "base_building" {
		t.Fatalf("冷卻過了就重建並延後：%+v", o)
	}
	if state, _, _ := e.b.tracker.State("cx"); state != "building" || len(e.h.deferred) != 1 {
		t.Fatalf("重建已開始：state=%s deferred=%d", state, len(e.h.deferred))
	}
}

func TestAMissingBaseIsBuiltOnDemandAndTheDueRunWaitsThenForks(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	run1 := e.activeRun("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if e.dispatch(occ) {
		t.Fatal("沒有基準不綁")
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "base_building" {
		t.Fatalf("沒有基準就開始建立並延後，不失敗：%+v", o)
	}
	if len(e.life.Calls()) != 0 {
		t.Fatal("建立前不重啟、不在舊 context 送")
	}
	if got := scalarStr(t, e.store, "SELECT id FROM runs WHERE bot_id = 'cx' AND ended_at IS NULL"); got != run1 {
		t.Fatalf("active run = %s", got)
	}
	if e.snap("cx") == nil {
		t.Fatal("基準要已建好")
	}
	if !e.dispatch(occ) {
		t.Fatal("建好後下一輪照常 fork")
	}
	if c := e.life.Calls(); len(c) != 1 || *c[0].opts.ForkSession != "sid-base" {
		t.Fatalf("calls = %+v", c)
	}
}

func TestADeletedRolloutFileFailsWithItsOwnCode(t *testing.T) {
	e := newBaseEnv(t)
	gone := filepath.Join(t.TempDir(), "rollout-gone.jsonl")
	e.endedSession("cx", "sid-base", &gone)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 3))
	if e.dispatch(occ) {
		t.Fatal("對話檔不見不綁")
	}
	status, errText := e.statusErr(occ)
	if status != "failed" || !strings.Contains(errText, "base_snapshot_rollout_missing") {
		t.Fatalf("%s %s", status, errText)
	}
	if len(e.life.Calls()) != 0 {
		t.Fatal("不能 fork")
	}
}

func TestAnExistingRolloutFileOrARemoteHostIsNotChecked(t *testing.T) {
	e := newBaseEnv(t)
	here := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(here, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.endedSession("cx", "sid-base", &here)
	e.lock("cx")
	if !e.dispatch(e.pending(e.fromBaseSchedule("cx", 0))) {
		t.Fatal("對話檔還在就照常 fork")
	}
	gone := filepath.Join(t.TempDir(), "gone.jsonl")
	e.endedSession("cx2", "sid-2", &gone)
	e.lock("cx2")
	exec(t, e.store, "UPDATE projects SET host = 'm4p' WHERE id = 'p1'")
	if !e.dispatch(e.pending(e.fromBaseSchedule("cx2", 0))) {
		t.Fatal("遠端主機的對話檔不在本機檢查")
	}
}

func TestForkStartErrorsAreClassified(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		status    string
		wait      string
		code      string
		retryable bool
	}{
		{"not_idle", ports.NewLcConflict("not_idle", nil), "pending", "bot_busy", "", false},
		{"no_longer_idle", ports.NewLcConflict("no_longer_idle", nil), "pending", "bot_busy", "", false},
		{"agy fork", ports.NewLcConflict("base_fork_failed", map[string]any{"code": "boom"}), "", "", "base_fork_failed", true},
		{"agy sqlite3", ports.NewLcConflict("base_fork_failed", map[string]any{"code": agySQLite3Missing}), "", "", agySQLite3Missing, false},
		{"other conflict", ports.NewLcConflict("kind_disabled", nil), "", "", "base_fork_start_failed", true},
		{"plain error", errors.New("pane gone"), "", "", "base_fork_start_failed", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newBaseEnv(t)
			e.endedSession("cx", "sid-base", nil)
			e.lock("cx")
			e.life.err = c.err
			occ := e.pending(e.fromBaseSchedule("cx", 1))
			if e.dispatch(occ) {
				t.Fatal("失敗不綁")
			}
			o := getOcc(t, e.store, occ)
			if c.wait != "" {
				if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != c.wait || o.AttemptNo != 1 {
					t.Fatalf("occurrence = %+v", o)
				}
				return
			}
			if o.Error == nil || !strings.HasPrefix(*o.Error, c.code+"：") {
				t.Fatalf("error = %v", o.Error)
			}
			if c.retryable != (o.Status == "pending" && o.AttemptNo == 2 && o.NextRetryAt != nil) {
				t.Fatalf("retryable=%v but occurrence = %+v", c.retryable, o)
			}
			if !c.retryable && o.Status != "failed" {
				t.Fatalf("status = %s", o.Status)
			}
		})
	}
}

func TestAForkedRunThatExitsOrNeverRunsFailsWithItsCode(t *testing.T) {
	for _, c := range []struct {
		name, state, code string
		ended             bool
	}{{"exited", "running", "base_fork_exited", true}, {"timeout", "starting", "base_fork_timeout", false}} {
		t.Run(c.name, func(t *testing.T) {
			e := newBaseEnv(t)
			e.endedSession("cx", "sid-base", nil)
			e.lock("cx")
			e.life.runState = c.state
			e.life.endNew = c.ended
			occ := e.pending(e.fromBaseSchedule("cx", 0))
			if e.dispatch(occ) {
				t.Fatal("不能綁")
			}
			status, errText := e.statusErr(occ)
			if status != "failed" || !strings.HasPrefix(errText, c.code+"：") {
				t.Fatalf("%s %s", status, errText)
			}
			if n := scalarInt(t, e.store, "SELECT COUNT(*) FROM turns"); n != 0 {
				t.Fatalf("不能送出：turns=%d", n)
			}
			if n := scalarInt(t, e.store, "SELECT COUNT(*) FROM schedule_attempts WHERE occurrence_id = ? AND started_at IS NOT NULL", occ); n != 1 {
				t.Fatalf("fork 前就記下這次開始的時間：%d", n)
			}
		})
	}
}

func TestWaitRunningPollsUntilTheForkedRunIsRunning(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	e.life.runState = "starting"
	e.b.timeout = time.Hour
	polls := 0
	e.b.wait = func(context.Context, time.Duration) bool {
		polls++
		exec(t, e.store, "UPDATE runs SET state = 'running' WHERE bot_id = 'cx' AND ended_at IS NULL")
		return true
	}
	if !e.dispatch(e.pending(e.fromBaseSchedule("cx", 0))) {
		t.Fatal("等到 running 後要綁")
	}
	if polls != 1 {
		t.Fatalf("polls = %d", polls)
	}
}

func TestAFailedForkRestartRetriesWhileTheScheduleAllowsIt(t *testing.T) {
	e := newBaseEnv(t)
	s := e.fromBaseSchedule("cx", 1)
	occ := e.pending(s)
	ctx := context.Background()
	if err := e.b.Fail(ctx, s, getOcc(t, e.store, occ), "base_fork_timeout", "等不到", true); err != nil {
		t.Fatal(err)
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.AttemptNo != 2 || o.NextRetryAt == nil || o.Error == nil || !strings.Contains(*o.Error, "base_fork_timeout") {
		t.Fatalf("occurrence = %+v", o)
	}
	if err := e.b.Fail(ctx, s, o, "base_fork_timeout", "等不到", true); err != nil {
		t.Fatal(err)
	}
	status, errText := e.statusErr(occ)
	if status != "failed" || !strings.Contains(errText, "base_fork_timeout") {
		t.Fatalf("額度用完就收成 failed：%s %s", status, errText)
	}
	if n := scalarInt(t, e.store, "SELECT COUNT(*) FROM schedule_attempts WHERE occurrence_id = ?", occ); n != 2 {
		t.Fatalf("attempts = %d", n)
	}
	if len(e.h.notices) != 1 || e.h.notices[0].Status != "failed" {
		t.Fatalf("只有最後一次失敗發通知：%+v", e.h.notices)
	}
}

func TestAStaleFailIsIgnored(t *testing.T) {
	e := newBaseEnv(t)
	s := e.fromBaseSchedule("cx", 1)
	occ := e.pending(s)
	stale := getOcc(t, e.store, occ)
	exec(t, e.store, "UPDATE schedule_occurrences SET attempt_no = 2 WHERE id = ?", occ)
	if err := e.b.Fail(context.Background(), s, stale, "base_fork_timeout", "x", false); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.statusErr(occ); status != "pending" {
		t.Fatalf("過期的 attempt 不能收掉 occurrence：%s", status)
	}
	if n := scalarInt(t, e.store, "SELECT COUNT(*) FROM schedule_attempts WHERE occurrence_id = ?", occ); n != 0 {
		t.Fatalf("attempts = %d", n)
	}
}

func TestAFailureBeforeSendingStillRecordsTheRunner(t *testing.T) {
	e := newBaseEnv(t)
	s := e.fromBaseSchedule("cx", 0)
	occ := e.pending(s)
	if err := e.b.Fail(context.Background(), s, getOcc(t, e.store, occ), "base_snapshot_missing", "沒有基準", false); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		v, err = OccurrenceView(context.Background(), q, getOcc(t, e.store, occ))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runner, _ := v["runner"].(map[string]any)
	if runner["bot_name"] != "cx" || runner["kind"] != "codex" || runner["source"] != "bot" {
		t.Fatalf("runner = %v", v["runner"])
	}
	attempts, _ := v["attempts"].([]map[string]any)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %v", v["attempts"])
	}
	if ar, _ := attempts[0]["runner"].(map[string]any); ar["bot_name"] != "cx" || ar["kind"] != "codex" {
		t.Fatalf("attempt runner = %v", attempts[0]["runner"])
	}
}

func TestADispatchToABotThatIsNoLongerCodexOrAgyFailsForGood(t *testing.T) {
	e := newBaseEnv(t)
	occ := e.pending(e.fromBaseSchedule("cx", 2))
	exec(t, e.store, "UPDATE bots SET kind = 'claude' WHERE id = 'cx'")
	if e.dispatch(occ) {
		t.Fatal("不能綁")
	}
	status, errText := e.statusErr(occ)
	if status != "failed" || !strings.HasPrefix(errText, "base_snapshot_unsupported_kind") {
		t.Fatalf("%s %s", status, errText)
	}
}

func TestWithoutTheOptionNothingForks(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	e.activeRun("cx")
	s := e.fromBaseSchedule("cx", 0)
	exec(t, e.store, "UPDATE schedules SET from_base = 0 WHERE id = ?", s.ID)
	occ := e.pending(s)
	if !enqueue(t, e.r, occ) {
		t.Fatal("from_base=0：照舊直接綁 turn")
	}
	if len(e.h.dispatched) != 0 || len(e.life.Calls()) != 0 {
		t.Fatalf("dispatched=%v calls=%v", e.h.dispatched, e.life.Calls())
	}
}

func TestDispatchRunsOneAtATimePerOccurrence(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	e.b.inFlight[occ] = struct{}{}
	e.b.Dispatch(context.Background(), occ)
	if len(e.life.Calls()) != 0 {
		t.Fatal("同一筆已在處理就不再跑")
	}
	delete(e.b.inFlight, occ)
	e.b.Dispatch(context.Background(), occ)
	if len(e.life.Calls()) != 1 || len(e.b.inFlight) != 0 {
		t.Fatalf("calls=%d inFlight=%v", len(e.life.Calls()), e.b.inFlight)
	}
}

func TestEnsureSkipsABotThatCannotTakeSchedules(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-1", nil)
	exec(t, e.store, "UPDATE bots SET managed_by = 'agent' WHERE id = 'cx'")
	if err := e.b.Ensure(context.Background(), "cx", "p1"); err != nil {
		t.Fatalf("ensure = %+v", err)
	}
	if e.snap("cx") != nil || e.events("base_snapshot_progress") != 0 {
		t.Fatal("不合格的 bot 什麼都不做")
	}
	if _, _, ok := e.b.tracker.State("cx"); ok {
		t.Fatal("不記失敗")
	}
}

func TestConcurrentBuildsForOneBotShareOneLock(t *testing.T) {
	e := newBaseEnv(t)
	e.life.session = "sid-born"
	e.life.entered = make(chan struct{}, 1)
	e.life.gate = make(chan struct{})
	done := make(chan *apierr.Error, 1)
	go func() { done <- e.b.Ensure(context.Background(), "cx", "p1") }()
	<-e.life.entered
	if e.b.lockFor("cx").TryLock() {
		t.Fatal("建立中的 bot 鎖要被持有")
	}
	if !e.b.lockFor("cx2").TryLock() {
		t.Fatal("別的 bot 不共用鎖")
	}
	close(e.life.gate)
	if err := <-done; err != nil {
		t.Fatalf("ensure = %+v", err)
	}
	if err := e.b.Ensure(context.Background(), "cx", "p1"); err != nil {
		t.Fatal(err)
	}
	if len(e.life.Calls()) != 1 {
		t.Fatalf("已有基準就不重做：%d", len(e.life.Calls()))
	}
}

func TestABuildThatFindsTheBaseAlreadyLockedUnderTheLockDoesNothing(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-1", nil)
	e.lock("cx")
	e.endedSession("cx", "sid-2", nil)
	made, err := e.b.ensureLocked(context.Background(), "cx", "p1")
	if err != nil || made {
		t.Fatalf("made=%v err=%+v", made, err)
	}
	if s := e.snap("cx"); s.SessionID != "sid-1" || e.events("base_snapshot_progress") != 0 {
		t.Fatalf("鎖內重查到基準就不再做：%+v", s)
	}
}

func TestAFromBaseOccurrenceWaitsForTheWindowBeforeForking(t *testing.T) {
	cases := map[string]func(*baseEnv){
		"held": func(e *baseEnv) {
			e.h.maint.SetHeld(&ports.WindowHeld{Resource: "maintenance", Owner: "test", Fence: 1, ExpiresAt: "2099-01-01T00:00:00.000Z"})
		},
		"unreadable": func(e *baseEnv) {
			e.h.maint.SetUnreadable(&ports.WindowUnreadable{Resource: "maintenance", Error: "test"})
		},
	}
	reasons := map[string]string{"held": "maintenance_window", "unreadable": "maintenance_unreadable"}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			e := newBaseEnv(t)
			e.endedSession("cx", "sid-base", nil)
			e.lock("cx")
			occ := e.pending(e.fromBaseSchedule("cx", 0))
			set(e)
			if e.dispatch(occ) {
				t.Fatal("窗口封鎖時不綁")
			}
			if n := len(e.life.Calls()); n != 0 {
				t.Fatalf("窗口封鎖時不 fork：calls = %d", n)
			}
			o := getOcc(t, e.store, occ)
			if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != reasons[name] || o.AttemptStartedAt != nil {
				t.Fatalf("occurrence = %+v", o)
			}
		})
	}
}

func TestAFromBaseOccurrenceOfAnIneligibleBotWaitsBeforeForking(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	exec(t, e.store, "UPDATE bots SET managed_by = 'child' WHERE id = 'cx'")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	if e.dispatch(occ) {
		t.Fatal("不合格的 bot 不綁")
	}
	if n := len(e.life.Calls()); n != 0 {
		t.Fatalf("不合格的 bot 不 fork：calls = %d", n)
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "bot_unavailable" {
		t.Fatalf("occurrence = %+v", o)
	}
}

func TestAForkedOccurrenceParkedByTheWindowIsNotForkedAgain(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	e.life.afterRun = func() {
		e.h.maint.SetHeld(&ports.WindowHeld{Resource: "maintenance", Owner: "test", Fence: 1, ExpiresAt: "2099-01-01T00:00:00.000Z"})
	}
	if e.dispatch(occ) {
		t.Fatal("fork 後窗口封鎖：先不綁")
	}
	if n := len(e.life.Calls()); n != 1 {
		t.Fatalf("calls = %d", n)
	}
	o := getOcc(t, e.store, occ)
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "maintenance_window" || o.AttemptStartedAt == nil {
		t.Fatalf("occurrence = %+v", o)
	}
	e.life.afterRun = nil
	e.h.maint.SetHeld(nil)
	if !e.dispatch(occ) {
		t.Fatal("窗口解除後綁成 turn")
	}
	if n := len(e.life.Calls()); n != 1 {
		t.Fatalf("窗口解除後不再 fork：calls = %d", n)
	}
	if got := getOcc(t, e.store, occ); got.Status != "queued" {
		t.Fatalf("occurrence = %+v", got)
	}
}

func parkForkedOccurrence(t *testing.T, e *baseEnv, occ string) string {
	t.Helper()
	e.life.afterRun = func() {
		e.h.maint.SetHeld(&ports.WindowHeld{Resource: "maintenance", Owner: "test", Fence: 1, ExpiresAt: "2099-01-01T00:00:00.000Z"})
	}
	if e.dispatch(occ) {
		t.Fatal("fork 後窗口封鎖：先不綁")
	}
	e.life.afterRun = nil
	e.h.maint.SetHeld(nil)
	return scalarStr(t, e.store, "SELECT id FROM runs WHERE bot_id = 'cx' AND ended_at IS NULL")
}

func TestAForkedOccurrenceForksAgainWhenItsForkedRunIsReplaced(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	forked := parkForkedOccurrence(t, e, occ)
	exec(t, e.store, "UPDATE runs SET state = 'stopped', ended_at = ? WHERE id = ?", db.Now(), forked)
	e.activeRun("cx")
	if !e.dispatch(occ) {
		t.Fatal("換了新的 run 後重新 fork 並綁成 turn")
	}
	if n := len(e.life.Calls()); n != 2 {
		t.Fatalf("換了新的 run 要重新 fork：calls = %d", n)
	}
}

func TestAForkedOccurrenceForksAgainWhenItsForkedRunHasATurn(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	forked := parkForkedOccurrence(t, e, occ)
	conv := scalarStr(t, e.store, "SELECT id FROM conversations WHERE bot_id = 'cx'")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t-used',?,?,'web','completed','pending',?)", conv, forked, db.Now())
	if !e.dispatch(occ) {
		t.Fatal("用過的 run 重新 fork 後綁成 turn")
	}
	if n := len(e.life.Calls()); n != 2 {
		t.Fatalf("同一 run 已有回合要重新 fork：calls = %d", n)
	}
}

func TestTheForkedRunIsNotExposedInTheOccurrenceView(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	parkForkedOccurrence(t, e, occ)
	if !strings.Contains(scalarStr(t, e.store, "SELECT runner_json FROM schedule_occurrences WHERE id = ?", occ), "fork_run_id") {
		t.Fatal("fork 身分要記在 runner_json")
	}
	var v map[string]any
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		v, err = OccurrenceView(context.Background(), q, getOcc(t, e.store, occ))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runner, ok := v["runner"].(map[string]any)
	if !ok || runner["bot_name"] != "cx" {
		t.Fatalf("runner = %#v", v["runner"])
	}
	if _, has := runner["fork_run_id"]; has {
		t.Fatalf("API runner 不得露出 fork_run_id：%#v", runner)
	}
}

func TestAFailedForkDropsItsRunMarkBeforeTheRetry(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "sid-base", nil)
	e.lock("cx")
	s := e.fromBaseSchedule("cx", 1)
	occ := e.pending(s)
	parkForkedOccurrence(t, e, occ)
	if err := e.b.Fail(context.Background(), getSched(t, e.store, s.ID), getOcc(t, e.store, occ), "base_fork_start_failed", "test", true); err != nil {
		t.Fatal(err)
	}
	o := getOcc(t, e.store, occ)
	if o.AttemptStartedAt != nil || o.Status != "pending" {
		t.Fatalf("occurrence = %+v", o)
	}
	if strings.Contains(scalarStr(t, e.store, "SELECT COALESCE(runner_json,'') FROM schedule_occurrences WHERE id = ?", occ), "fork_run_id") {
		t.Fatal("重試前不得留下舊的 fork 身分")
	}
}

func TestMissingBaseWaitsBeforeBuilding(t *testing.T) {
	for _, reason := range []string{"maintenance_window", "bot_unavailable"} {
		t.Run(reason, func(t *testing.T) {
			e := newBaseEnv(t)
			occ := e.pending(e.fromBaseSchedule("cx", 0))
			if reason == "maintenance_window" {
				e.h.maint.SetHeld(&ports.WindowHeld{Resource: "maintenance", Owner: "test", Fence: 1, ExpiresAt: "2099-01-01T00:00:00.000Z"})
			} else {
				exec(t, e.store, "UPDATE bots SET managed_by='child' WHERE id='cx'")
			}
			e.life.session = "born"
			if e.dispatch(occ) || len(e.life.Calls()) != 0 {
				t.Fatal("blocked build started bot")
			}
			if o := getOcc(t, e.store, occ); o.WaitingReason == nil || *o.WaitingReason != reason {
				t.Fatalf("occurrence = %+v", o)
			}
		})
	}
}

func TestParkedForkUsesReplacementBase(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "old", nil)
	e.lock("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	parkForkedOccurrence(t, e, occ)
	exec(t, e.store, "UPDATE bot_base_snapshots SET session_id='new' WHERE bot_id='cx'")
	if !e.dispatch(occ) {
		t.Fatal("not queued")
	}
	if calls := e.life.Calls(); len(calls) != 2 || !calls[1].restart || *calls[1].opts.ForkSession != "new" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestInterruptedRestartReusesFork(t *testing.T) {
	e := newBaseEnv(t)
	e.endedSession("cx", "base", nil)
	e.lock("cx")
	e.activeRun("cx")
	occ := e.pending(e.fromBaseSchedule("cx", 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.life.afterRun = cancel
	if ok, err := e.b.DispatchOnce(ctx, occ); ok || err == nil {
		t.Fatalf("dispatch = %v, %v", ok, err)
	}
	e.life.afterRun = nil
	if !e.dispatch(occ) || len(e.life.Calls()) != 1 {
		t.Fatalf("calls = %+v", e.life.Calls())
	}
}
