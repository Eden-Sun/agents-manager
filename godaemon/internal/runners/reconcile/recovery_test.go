package reconcile

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type fakeTurns struct {
	mu        sync.Mutex
	pollers   map[string]string
	stalls    map[string]int
	emitted   []string
	blocked   atomic.Bool
	settleErr error
	adopted   map[string]bool
	sendNows  int
	ended     int
	queue     int
	restamps  int
}

func newFakeTurns() *fakeTurns {
	return &fakeTurns{pollers: map[string]string{}, stalls: map[string]int{}, adopted: map[string]bool{}}
}

func (f *fakeTurns) AdoptUnboundSendNows(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendNows++
	return !f.blocked.Load()
}

func (f *fakeTurns) RearmQueueRetries(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue++
	if f.blocked.Load() {
		return errInjected
	}
	return nil
}

func (f *fakeTurns) AdoptTurnsOfEndedRuns(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended++
	return !f.blocked.Load()
}

func (f *fakeTurns) RearmQueuedPromptRestamps(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restamps++
	if f.blocked.Load() {
		return errInjected
	}
	return nil
}

func (f *fakeTurns) SettleOwedDeliveries(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settleErr
}

func (f *fakeTurns) HasProgressPoller(runID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.pollers[runID]
	return ok
}

func (f *fakeTurns) AdoptInterruptedOnRestart(_ context.Context, run db.Run, _ db.Turn) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.adopted[run.ID], nil
}

func (f *fakeTurns) ArmProgress(_ context.Context, runID, _, turnID string) {
	f.mu.Lock()
	f.pollers[runID] = turnID
	f.mu.Unlock()
}

func (f *fakeTurns) ArmStall(_ context.Context, runID, _, _ string) {
	f.mu.Lock()
	f.stalls[runID]++
	f.mu.Unlock()
}

func (f *fakeTurns) EmitTurn(_ context.Context, turnID string) {
	f.mu.Lock()
	f.emitted = append(f.emitted, turnID)
	f.mu.Unlock()
}

func (f *fakeTurns) polled(run string) bool { return f.HasProgressPoller(run) }

func (f *fakeTurns) stall(run string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stalls[run]
}

type recEnv struct {
	*env
	turns *fakeTurns
	rec   *Recovery
}

func newRecEnv(t *testing.T) *recEnv {
	t.Helper()
	e := newEnv(t)
	turns := newFakeTurns()
	rec, err := NewRecovery(RecoveryDeps{Store: e.store, Turns: turns, Locks: appstate.NewBotLocks()})
	if err != nil {
		t.Fatal(err)
	}
	return &recEnv{env: e, turns: turns, rec: rec}
}

func ago(d time.Duration) string { return time.Now().UTC().Add(-d).Format("2006-01-02T15:04:05.000Z") }

func (re *recEnv) aRun(bot, state, startedAt string) string {
	re.n++
	id := "run-" + bot
	re.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,?,'idle',?)", id, bot, state, startedAt)
	return id
}

func (re *recEnv) aTurn(bot string, run *string, status, delivery, createdAt string, deliveredAt *string) string {
	re.t.Helper()
	conv, err := db.EnsureConversationID(context.Background(), re.store, bot)
	if err != nil {
		re.t.Fatal(err)
	}
	re.n++
	id := db.NewULID()
	re.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,delivered_at) VALUES (?,?,?,'web',?,?,?,?)",
		id, conv, run, status, delivery, createdAt, deliveredAt)
	return id
}

func (re *recEnv) delivery(turn string) string {
	re.t.Helper()
	return re.strings("SELECT delivery FROM turns WHERE id=?", turn)[0]
}

func strp(s string) *string { return &s }

func TestAPromptCaughtMidDeliveryByARestartIsMarkedUnknown(t *testing.T) {
	re := newRecEnv(t)
	bot := re.bot("mid-flight", "claude", "p-local")
	run := re.aRun(bot, "running", db.Now())
	turn := re.aTurn(bot, &run, "in_flight", "pending", db.Now(), nil)
	re.exec("UPDATE turns SET auto_resend=1 WHERE id=?", turn)
	re.rec.boot = "9999-01-01"
	re.rec.Pass(context.Background())
	got := re.strings("SELECT delivery||'|'||status||'|'||auto_resend||'|'||(delivered_at IS NOT NULL) FROM turns WHERE id=?", turn)[0]
	if got != "unknown|in_flight|0|1" {
		t.Fatal(got)
	}
	if len(re.turns.emitted) != 1 || !re.turns.polled(run) {
		t.Fatal("emitted once and the poller re-armed")
	}
	re.exec("UPDATE turns SET delivery='ok' WHERE id=?", turn)
	rec2, _ := NewRecovery(re.rec.deps)
	rec2.boot = "9999-01-01"
	re.turns.pollers = map[string]string{}
	rec2.Pass(context.Background())
	if re.delivery(turn) != "ok" {
		t.Fatal("an ok delivery is left alone")
	}
}

func TestAQueuedTurnSentJustBeforeARestartGetsItsWatchdogBack(t *testing.T) {
	re := newRecEnv(t)
	longAgo := ago(30 * time.Minute)
	var runs []string
	for _, c := range []struct {
		name string
		at   *string
	}{{"flushed", strp(db.Now())}, {"old", nil}} {
		bot := re.bot(c.name, "claude", "p-local")
		run := re.aRun(bot, "running", db.Now())
		re.aTurn(bot, &run, "in_flight", "ok", longAgo, c.at)
		runs = append(runs, run)
	}
	re.rec.boot = "9999-01-01"
	re.rec.Pass(context.Background())
	if re.turns.stall(runs[0]) != 1 || re.turns.stall(runs[1]) != 0 {
		t.Fatal("排隊很久、剛送出：要補；沒有 delivered_at 的舊列照舊看 created_at")
	}
}

func TestOnlyAFreshlySentTurnGetsItsWatchdogBack(t *testing.T) {
	now := time.Now().UTC()
	iso := func(d time.Duration) string { return now.Add(-d).Format("2006-01-02T15:04:05.000Z07:00") }
	for d, want := range map[time.Duration]bool{5 * time.Second: true, 119 * time.Second: true, 120 * time.Second: true, 121 * time.Second: false, -time.Second: false, 3 * time.Hour: false} {
		if freshEnoughAt(iso(d), now) != want {
			t.Errorf("%v: want %v", d, want)
		}
	}
	if freshEnoughAt("not-a-time", now) {
		t.Fatal("讀不懂時間就不要補")
	}
}

func TestAStartupRecoveryThatCannotReadTurnsCatchesUpOnceTheDBDoes(t *testing.T) {
	re := newRecEnv(t)
	longAgo := ago(30 * time.Minute)
	flying := re.bot("flying", "claude", "p-local")
	rFlying := re.aRun(flying, "running", longAgo)
	re.aTurn(flying, &rFlying, "in_flight", "ok", longAgo, strp(db.Now()))
	orphan := re.bot("orphan", "claude", "p-local")
	rOrphan := re.aRun(orphan, "running", longAgo)
	tOrphan := re.aTurn(orphan, &rOrphan, "in_flight", "pending", longAgo, nil)
	re.hide("turns")
	re.turns.blocked.Store(true)
	if re.rec.Pass(context.Background()) {
		t.Fatal("an unreadable pass is not done")
	}
	if re.turns.polled(rFlying) || re.turns.polled(rOrphan) || re.turns.stall(rFlying) != 0 {
		t.Fatal("讀不到：這一次什麼都沒接回")
	}
	re.unhide("turns")
	if re.delivery(tOrphan) != "pending" {
		t.Fatal("untouched")
	}
	re.turns.blocked.Store(false)
	if !re.rec.Pass(context.Background()) {
		t.Fatal("caught up")
	}
	if !re.turns.polled(rFlying) || !re.turns.polled(rOrphan) || re.turns.stall(rFlying) != 1 || re.delivery(tOrphan) != "unknown" {
		t.Fatal("DB 恢復之後全部接回")
	}
	if re.turns.stall(rOrphan) != 0 {
		t.Fatal("送到一半的那一筆不補 watchdog")
	}
	re.rec.Pass(context.Background())
	if re.turns.stall(rFlying) != 1 {
		t.Fatal("接回之後不再掛第二次")
	}
}

func TestTheStartupRecoveryRetriesOnlyWhatItStillOwes(t *testing.T) {
	re := newRecEnv(t)
	longAgo := ago(30 * time.Minute)
	flying := re.bot("flying", "claude", "p-local")
	rFlying := re.aRun(flying, "running", longAgo)
	re.aTurn(flying, &rFlying, "in_flight", "ok", longAgo, strp(db.Now()))
	orphan := re.bot("orphan", "claude", "p-local")
	rOrphan := re.aRun(orphan, "running", longAgo)
	tOrphan := re.aTurn(orphan, &rOrphan, "in_flight", "pending", longAgo, nil)
	idle := re.bot("idle", "claude", "p-local")
	rIdle := re.aRun(idle, "running", longAgo)
	if _, err := re.raw.Exec(`CREATE TRIGGER orphan_unwritable BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery = 'unknown' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	if re.rec.Pass(context.Background()) {
		t.Fatal("still owes the orphan")
	}
	if re.turns.stall(rFlying) != 1 || !re.turns.polled(rFlying) || re.turns.polled(rOrphan) {
		t.Fatal("讀得到的那一個當場接回；收不成 unknown 就先不掛")
	}
	re.aTurn(idle, &rIdle, "in_flight", "unknown", db.Now(), strp(db.Now()))
	re.rec.Pass(context.Background())
	if re.turns.polled(rIdle) || re.turns.stall(rFlying) != 1 || re.delivery(tOrphan) != "pending" {
		t.Fatal("開機時就沒欠的 run 不碰；背景重試只碰還欠著的")
	}
	if _, err := re.raw.Exec("DROP TRIGGER orphan_unwritable"); err != nil {
		t.Fatal(err)
	}
	if !re.rec.Pass(context.Background()) || !re.turns.polled(rOrphan) || re.delivery(tOrphan) != "unknown" || re.turns.stall(rFlying) != 1 {
		t.Fatal("寫得進去之後接回，從頭到尾只掛一次")
	}
}

func TestTheStartupRecoveryLeavesWhatThisProcessAlreadyOwnsAlone(t *testing.T) {
	re := newRecEnv(t)
	longAgo := ago(30 * time.Minute)
	flying := re.bot("flying", "claude", "p-local")
	rFlying := re.aRun(flying, "running", longAgo)
	re.aTurn(flying, &rFlying, "in_flight", "ok", longAgo, strp(db.Now()))
	taken := re.bot("taken", "claude", "p-local")
	rTaken := re.aRun(taken, "running", longAgo)
	tTaken := re.aTurn(taken, &rTaken, "in_flight", "ok", longAgo, strp(db.Now()))
	re.hide("runs")
	re.rec.Pass(context.Background())
	if re.turns.polled(rFlying) {
		t.Fatal("run 清單讀不到：這一次什麼都沒接回")
	}
	re.turns.ArmProgress(context.Background(), rTaken, taken, tTaken)
	re.turns.ArmStall(context.Background(), rTaken, taken, tTaken)
	re.unhide("runs")
	re.rec.boot = ago(time.Minute)
	fresh := re.bot("fresh", "claude", "p-local")
	rFresh := re.aRun(fresh, "running", db.Now())
	re.aTurn(fresh, &rFresh, "in_flight", "ok", db.Now(), strp(db.Now()))
	re.rec.Pass(context.Background())
	if !re.turns.polled(rFlying) || re.turns.stall(rFlying) != 1 {
		t.Fatal("開機前就在跑的那一個接回來")
	}
	if re.turns.stall(rTaken) != 1 || re.turns.polled(rFresh) || re.turns.stall(rFresh) != 0 {
		t.Fatal("這個行程已經盯著的不再掛一次；重啟之後才開始的 run 不是開機恢復的事")
	}
}

func TestD3b2RearmKeepsAPIAndReadErrorDebtButAdoptsCLI(t *testing.T) {
	re := newRecEnv(t)
	api := re.bot("d3b2-api-progress", "claude-api", "p-local")
	cli := re.bot("d3b2-cli-progress", "claude", "p-local")
	var turns []string
	for _, b := range []string{api, cli} {
		r := re.aRun(b, "running", db.Now())
		turns = append(turns, re.aTurn(b, &r, "in_flight", "pending", db.Now(), nil))
	}
	re.rec.boot = "9999-01-01"
	re.hide("bots")
	re.rec.rearmInFlight(context.Background())
	re.unhide("bots")
	if len(re.rec.runs) != 2 {
		t.Fatal(re.rec.runs)
	}
	re.rec.rearmInFlight(context.Background())
	if re.delivery(turns[0]) != "pending" || re.delivery(turns[1]) != "unknown" || len(re.rec.runs) != 0 {
		t.Fatal("api skipped, cli adopted")
	}
}

func TestD3b2RearmMissingBotKeepsDebtAndProcessesCLI(t *testing.T) {
	re := newRecEnv(t)
	missing := re.bot("d3b2-missing", "claude", "p-local")
	cli := re.bot("d3b2-cli", "claude", "p-local")
	var turns []string
	var runs []string
	for _, b := range []string{missing, cli} {
		r := re.aRun(b, "running", db.Now())
		runs = append(runs, r)
		turns = append(turns, re.aTurn(b, &r, "in_flight", "pending", db.Now(), nil))
	}
	if _, err := re.raw.Exec("PRAGMA foreign_keys=OFF; DELETE FROM bots WHERE id='" + missing + "'"); err != nil {
		t.Fatal(err)
	}
	re.rec.boot = "9999-01-01"
	re.rec.rearmInFlight(context.Background())
	if _, ok := re.rec.runs[runs[0]]; !ok {
		t.Fatal("a missing bot keeps its debt")
	}
	if re.delivery(turns[0]) != "pending" || re.delivery(turns[1]) != "unknown" {
		t.Fatal("cli processed")
	}
}

func TestRecoveryWaitsForOwedDeliveriesAndInterruptedTurns(t *testing.T) {
	re := newRecEnv(t)
	bot := re.bot("owed", "claude", "p-local")
	run := re.aRun(bot, "running", ago(time.Hour))
	re.aTurn(bot, &run, "in_flight", "ok", db.Now(), strp(db.Now()))
	re.turns.settleErr = errors.New("busy")
	if re.rec.Pass(context.Background()) || re.turns.polled(run) {
		t.Fatal("unsettled deliveries keep the turn waiting")
	}
	re.turns.settleErr = nil
	re.turns.adopted[run] = true
	if !re.rec.Pass(context.Background()) || re.turns.polled(run) {
		t.Fatal("an interrupted turn adopted on restart needs no poller")
	}
}

func TestRecoveryIsTheRunnersStartupPass(t *testing.T) {
	re := newRecEnv(t)
	var _ StartupRecovery = re.rec
	var z *Recovery
	if z.Pass(context.Background()) {
		t.Fatal("zero recovery fails closed")
	}
	if _, err := NewRecovery(RecoveryDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
}
