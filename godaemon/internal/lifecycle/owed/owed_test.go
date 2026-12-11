package owed

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var (
	_ prompt.OwedDelivery = (*Service)(nil)
	_ queue.Owed          = (*Service)(nil)
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const rustFile = "../../../../crates/am-lifecycle/src/lifecycle/owed_delivery.rs"

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','owed','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','2026-01-01T00:00:00.000Z');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, auto_resend) VALUES ('t','c','r','web','in_flight','pending','crid','2026-01-01T00:00:01.000Z',0);
CREATE TABLE lose_delivery (on_ INTEGER);
CREATE TRIGGER lost_delivery_write BEFORE UPDATE OF delivery ON turns WHEN (SELECT COUNT(*) FROM lose_delivery) > 0 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;
CREATE TABLE refuse_requeue_on (on_ INTEGER);
CREATE TRIGGER refuse_requeue BEFORE UPDATE OF status ON turns WHEN OLD.status='in_flight' AND NEW.status='queued' AND (SELECT COUNT(*) FROM refuse_requeue_on) > 0 BEGIN SELECT RAISE(ABORT,'injected'); END;
`

type lazyMarker struct{ p *prompt.Prompts }

func (m *lazyMarker) MarkDelivery(ctx context.Context, turn string, rec stop.DeliveryRecord, at string) error {
	return m.p.MarkDelivery(ctx, turn, rec, at)
}

type fakes struct {
	mu       sync.Mutex
	store    *db.CoreStore
	armed    []string
	turns    []string
	messages []string
	queued   []string
	overrun  bool
}

func (f *fakes) ArmAfterOwedWrite(_ context.Context, run ports.RunID, _ ports.BotID, turn ports.TurnID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = append(f.armed, run+"|"+turn)
}
func (f *fakes) requeue(ctx context.Context, call string, turn ports.TurnID) error {
	f.mu.Lock()
	f.queued = append(f.queued, call+":"+turn)
	overrun := f.overrun
	f.mu.Unlock()
	if overrun {
		ctx = db.WithWriteTxBudget(ctx, 20*time.Millisecond)
	}
	return f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET status='queued', run_id=NULL WHERE id=? AND status='in_flight'", turn)
		if err != nil && overrun {
			time.Sleep(80 * time.Millisecond)
		}
		return err
	})
}
func (f *fakes) PutBack(ctx context.Context, _ ports.BotID, _ string, turn ports.TurnID, _, _ string) error {
	return f.requeue(ctx, "putback", turn)
}
func (f *fakes) ReleaseClaim(ctx context.Context, _ ports.BotID, turn ports.TurnID, _ string) error {
	return f.requeue(ctx, "release", turn)
}
func (f *fakes) EmitTurn(_ context.Context, turn ports.TurnID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, turn)
}
func (f *fakes) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, m.Content)
}
func (f *fakes) Emit(context.Context, string, any) error                        { return nil }
func (f *fakes) TurnChanged(context.Context, ports.TurnID) error                { return nil }
func (f *fakes) Begin(context.Context, ports.BotID, ports.TurnID, string) error { return nil }

type env struct {
	locks *appstate.BotLocks
	s     *Service
	f     *fakes
	store *db.CoreStore
	clock *portstest.FakeClock
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	clock := portstest.NewFakeClock(time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC).UnixMilli())
	tasks := appstate.NewBackground()
	t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	f := &fakes{store: store}
	marker := &lazyMarker{}
	locks := appstate.NewBotLocks()
	s, err := New(Deps{Store: store, Locks: locks, Clock: clock, Tasks: tasks, Marker: marker, LateProof: f, Queue: f, Events: f})
	if err != nil {
		t.Fatal(err)
	}
	p, err := prompt.NewPrompts(prompt.StoreDeps{Store: store, Clock: clock, Tasks: tasks, Emit: f, Turns: f, Owed: s, Images: f})
	if err != nil {
		t.Fatal(err)
	}
	marker.p = p
	return &env{locks: locks, s: s, f: f, store: store, clock: clock}
}

func (e *env) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := e.store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) lose(t *testing.T) { e.exec(t, "INSERT INTO lose_delivery VALUES (1)") }
func (e *env) heal(t *testing.T) { e.exec(t, "DELETE FROM lose_delivery") }

func (e *env) turn(t *testing.T, id string) db.Turn {
	t.Helper()
	var out *db.Turn
	if err := e.store.Read(func(c db.CoreConn) error {
		var err error
		out, err = db.Fetch[db.Turn](testCtx, c, id)
		return err
	}); err != nil || out == nil {
		t.Fatalf("turn %s: %v", id, err)
	}
	return *out
}

func (e *env) notes(t *testing.T, turn string) []string {
	t.Helper()
	var out []string
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, "SELECT content FROM messages WHERE turn_id=? AND role='system'", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func eq[T comparable](t *testing.T, got, want T, msg ...string) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v %v", got, want, msg)
	}
}

func submitted() stop.DeliveryRecord { return stop.DeliveryRecord{Stored: "ok", Verified: true} }

func TestATypedPromptWhoseDeliveryWriteIsLostIsNotReportedAsDelivered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	err := e.s.Delivered(testCtx, "b", "t", submitted())
	eq(t, err != nil, true, "寫不進去回錯")
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "in_flight|pending", "寫不進去就是還沒寫")
	lc := e.s.UncommittedAnswer(tr, "m")
	if lc == nil {
		t.Fatal("in_flight＋pending 要回 503")
	}
	eq(t, lc.Kind, ports.LcUncommitted)
	eq(t, lc.Body["error"], any(UncommittedError))
	eq(t, lc.Body["delivery"], any("ok"), "看到的是送到了")
	eq(t, lc.Body["sent"], any(true))
	eq(t, lc.Body["retryable"], any(true))
	eq(t, lc.Body["run_id"], any("r"))
}

func TestATypedButUnprovablePromptKeepsItsNoResendEvidenceThroughALostWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	rec := stop.DeliveryRecord{Stored: "ok", Verified: false, AutoResend: false}
	eq(t, e.s.Delivered(testCtx, "b", "t", rec) != nil, true)
	answer, ok := e.s.Answer("t")
	eq(t, answer+"|"+boolStr(ok), "unverified|true")
	eq(t, e.turn(t, "t").AutoResend, int64(0))
	e.heal(t)
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
	tr := e.turn(t, "t")
	eq(t, tr.Delivery, "ok")
	eq(t, tr.DeliveryVerified, int64(0))
	eq(t, tr.AutoResend, int64(0))
	eq(t, tr.ResendCount, int64(1), "重送額度用掉")
	_, ok = e.s.Answer("t")
	eq(t, ok, false)
}

func TestRetryingTheSameRequestNeverTypesItAgainAndAnswersOnceTheWriteLands(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	sentAt := "2026-09-16T12:00:00.000Z"
	eq(t, e.s.DeliveredAt(testCtx, "b", "t", submitted(), sentAt) != nil, true)
	eq(t, e.s.SettleLocked(testCtx, "b") != nil, true, "DB 還壞著")
	again := e.s.UncommittedAnswer(e.turn(t, "t"), "m")
	if again == nil {
		t.Fatal("DB 還壞著：同一個 crid 重問仍是 503")
	}
	eq(t, again.Body["turn_id"], any("t"), "重問指向同一個 turn")
	eq(t, again.Body["delivery"], any("ok"))
	e.heal(t)
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "in_flight|ok")
	eq(t, tr.DeliveryVerified, int64(1))
	eq(t, *tr.DeliveredAt, sentAt, "送達時間是送出的那一刻")
	eq(t, e.s.UncommittedAnswer(tr, "m") == nil, true, "DB 好了：同一個 crid 重問拿到寫好的 ok，不是 503")
}

func TestOnlyAnInFlightTurnStillPendingAnswersUncommitted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()) != nil, true)
	tr := e.turn(t, "t")
	eq(t, e.s.UncommittedAnswer(tr, "m") != nil, true, "in_flight＋pending＝503")
	for _, status := range []string{"queued", "completed", "failed", "interrupted"} {
		other := tr
		other.Status = status
		eq(t, e.s.UncommittedAnswer(other, "m") == nil, true, status+"：不是 in_flight 就不回 503，即使帳還欠著")
	}
	for _, delivery := range []string{"ok", "unverified", "unknown", "failed"} {
		other := tr
		other.Delivery = delivery
		eq(t, e.s.UncommittedAnswer(other, "m") == nil, true, delivery+"：送達已寫就不回 503")
	}
	eq(t, e.s.Owes("b"), 1)
}

func TestClosingATurnAnotherPathAlreadySettledLeavesItsDeliveryAlone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec(t, "UPDATE turns SET status='completed', delivery='ok', delivery_verified=1 WHERE id='t'")
	applied, err := e.s.Closed(testCtx, "b", "t", "failed", "agent_blocked")
	eq(t, err, error(nil))
	eq(t, applied, false)
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "completed|ok", "只改還 pending 的送達")
	eq(t, len(e.notes(t, "t")), 0)
}

func TestALaterOwedWriteForTheSameTurnReplacesTheEarlierOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()) != nil, true)
	_, err := e.s.Closed(testCtx, "b", "t", "failed", "agent_blocked")
	eq(t, err != nil, true)
	eq(t, e.s.Owes("b"), 1, "同一個 turn 只留一筆")
	answer, _ := e.s.Answer("t")
	eq(t, answer, "failed", "留下的是最後那筆")
}

func TestAnOwedReleaseIsRetriedAsAReleaseAndAPutBackAsAPutBack(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"release", "putback"} {
		e := newEnv(t)
		e.exec(t, "INSERT INTO refuse_requeue_on VALUES (1)")
		var err error
		if call == "release" {
			err = e.s.ReleaseClaim(testCtx, "b", "t", "2026-09-16T12:05:00.000Z")
		} else {
			err = e.s.PutBack(testCtx, "b", "c", "t", "login", "wait")
		}
		eq(t, err != nil, true)
		e.exec(t, "DELETE FROM refuse_requeue_on")
		eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
		e.f.mu.Lock()
		got := strings.Join(e.f.queued, ",")
		e.f.mu.Unlock()
		eq(t, got, call+":t,"+call+":t", call)
		eq(t, e.turn(t, "t").Status, "queued")
	}
}

func TestTheTimedRetryWaitsForTheBotLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()) != nil, true)
	e.heal(t)
	guard, err := e.locks.LockBot(testCtx, "b")
	if err != nil {
		t.Fatal(err)
	}
	e.clock.BlockUntilWaiters(1)
	e.clock.Advance(time.Second)
	time.Sleep(200 * time.Millisecond)
	eq(t, e.s.Owes("b"), 1, "bot 鎖被佔著：定時重試不補")
	eq(t, e.turn(t, "t").Delivery, "pending")
	guard.Unlock()
	deadline := time.Now().Add(20 * time.Second)
	for e.s.Owes("b") > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	eq(t, e.s.Owes("b"), 0, "放鎖後補上")
	eq(t, e.turn(t, "t").Delivery, "ok")
}

func TestOwedWritesOutliveTheCallersContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()) != nil, true)
	e.heal(t)
	gone, cancel := context.WithCancel(testCtx)
	cancel()
	eq(t, e.s.SettleLocked(gone, "b"), error(nil), "補寫不跟著呼叫端取消")
	eq(t, e.turn(t, "t").Delivery, "ok")
	e.exec(t, "UPDATE turns SET delivery='pending', delivery_verified=0 WHERE id='t'")
	eq(t, e.s.Delivered(gone, "b", "t", submitted()), error(nil), "第一次寫也不跟著取消")
	eq(t, e.turn(t, "t").Delivery, "ok")
}

func TestAnAgentBlockedRefusalWhoseFailWriteIsLostIsNotAPlainFailed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	_, err := e.s.Closed(testCtx, "b", "t", "failed", "herdr 拒收（agent_blocked）")
	eq(t, err != nil, true)
	eq(t, e.turn(t, "t").Status, "in_flight", "寫不進去就是還沒收")
	lc := e.s.UncommittedAnswer(e.turn(t, "t"), "m")
	eq(t, lc.Body["delivery"], any("failed"))
	eq(t, lc.Body["sent"], any(false))
	e.heal(t)
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "failed|failed")
	notes := e.notes(t, "t")
	eq(t, len(notes), 1)
	eq(t, strings.Contains(notes[0], "agent_blocked"), true)
	eq(t, strings.Join(e.f.messages, ","), notes[0])
	eq(t, e.s.UncommittedAnswer(tr, "m") == nil, true)
}

func TestAnOwedRefusalOnATurnAnotherPathClosedStillRecordsThatNothingWasSent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	_, err := e.s.Closed(testCtx, "b", "t", "failed", "agent_blocked")
	eq(t, err != nil, true)
	e.heal(t)
	if err := e.store.Write(testCtx, func(q db.CoreConn) error {
		_, err := turnctl.FailOn(testCtx, q, "t", turnctl.DeliveryKeep, "run ended")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eq(t, e.s.settle(testCtx, "b"), error(nil))
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "failed|failed", "一個字都沒進去：送達不留 pending")
	eq(t, len(e.notes(t, "t")), 0, "別的路先收掉：不補說明")
	_, ok := e.s.Answer("t")
	eq(t, ok, false)
}

func TestTheTimedRetryAloneSettlesAnOwedDeliveryWithItsOriginalTime(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	sentAt := "2026-09-16T12:00:00.000Z"
	eq(t, e.s.DeliveredAt(testCtx, "b", "t", submitted(), sentAt) != nil, true)
	eq(t, e.s.settle(testCtx, "b") != nil, true, "DB 還沒好：這一輪補不上")
	answer, _ := e.s.Answer("t")
	eq(t, answer, "ok", "帳留著")
	e.heal(t)
	e.clock.AdvanceWithWaiters(time.Second, 1)
	deadline := time.Now().Add(20 * time.Second)
	for e.s.Owes("b") > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	eq(t, e.s.Owes("b"), 0, "定時重試補上")
	tr := e.turn(t, "t")
	eq(t, tr.Delivery, "ok")
	eq(t, tr.DeliveryVerified, int64(1))
	eq(t, *tr.DeliveredAt, sentAt)
}

func TestAnUnknownOwedDeliveryArmsTheLateProofOnceWritten(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.lose(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", stop.DeliveryRecord{Stored: "unknown"}) != nil, true)
	eq(t, len(e.f.armed), 0)
	e.heal(t)
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil))
	eq(t, strings.Join(e.f.armed, ","), "r|t")
	eq(t, e.turn(t, "t").Delivery, "unknown")
}

func TestALaterWriteThatLandsClearsTheOlderDebtForTheSameTurn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sentAt := "2026-09-16T12:00:00.000Z"
	e.lose(t)
	eq(t, e.s.DeliveredAt(testCtx, "b", "t", submitted(), sentAt) != nil, true)
	answer, _ := e.s.Answer("t")
	eq(t, answer, "ok", "記成欠著")
	e.heal(t)
	eq(t, e.s.Delivered(testCtx, "b", "t", submitted()), error(nil))
	_, ok := e.s.Answer("t")
	eq(t, ok, false, "寫成了就不再欠")
	eq(t, *e.turn(t, "t").DeliveredAt, sentAt, "送達時間是最早送出的那一刻")
	e.exec(t, "UPDATE turns SET delivery='unknown', delivery_verified=0 WHERE id='t'")
	eq(t, e.s.settle(testCtx, "b"), error(nil))
	tr := e.turn(t, "t")
	eq(t, tr.Delivery, "unknown", "舊帳不會把較新的結果蓋回去")
	eq(t, tr.DeliveryVerified, int64(0))
}

func TestAPutBackWhoseQueueSlotWasTakenClosesTheTurnAsFailedInsteadOfRetryingForever(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec(t, "UPDATE turns SET queue_class='relay' WHERE id='t'")
	e.exec(t, "INSERT INTO refuse_requeue_on VALUES (1)")
	eq(t, e.s.PutBack(testCtx, "b", "c", "t", "login", "wait") != nil, true)
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "in_flight|pending")
	eq(t, e.s.Owes("b"), 1, "記成欠著")
	answer, _ := e.s.Answer("t")
	eq(t, answer, "queued")
	e.exec(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, queue_class, created_at) VALUES ('p2','c','web','queued','pending','crid-p2','P2','relay','t')")
	e.exec(t, "DELETE FROM refuse_requeue_on")
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil), "名額被佔走：收成 failed")
	tr = e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "failed|failed")
	notes := e.notes(t, "t")
	eq(t, len(notes), 1)
	eq(t, notes[0], SlotTakenNote)
	eq(t, e.s.Owes("b"), 0, "帳清掉")
	eq(t, e.turn(t, "p2").Status, "queued", "後來那則留在佇列")
}

func TestATakenQueueSlotThatAlsoOverranTheWriteBudgetStillClosesAsFailed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec(t, "UPDATE turns SET queue_class='relay' WHERE id='t'")
	e.exec(t, "INSERT INTO refuse_requeue_on VALUES (1)")
	eq(t, e.s.PutBack(testCtx, "b", "c", "t", "login", "wait") != nil, true)
	e.exec(t, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, queue_class, created_at) VALUES ('p2','c','web','queued','pending','crid-p2','P2','relay','t')")
	e.exec(t, "DELETE FROM refuse_requeue_on")
	e.f.mu.Lock()
	e.f.overrun = true
	e.f.mu.Unlock()
	eq(t, e.s.SettleLocked(testCtx, "b"), error(nil), "唯一鍵衝突與預算逾時同時發生：照 Rust 看錯誤碼收成 failed")
	tr := e.turn(t, "t")
	eq(t, tr.Status+"|"+tr.Delivery, "failed|failed")
	eq(t, e.notes(t, "t")[0], SlotTakenNote)
	eq(t, e.s.Owes("b"), 0)
}

func TestAReleasedClaimIsWrittenAndLeavesNoDebt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	eq(t, e.s.ReleaseClaim(testCtx, "b", "t", "2026-09-16T12:05:00.000Z"), error(nil))
	eq(t, e.turn(t, "t").Status, "queued")
	eq(t, e.s.Owes("b"), 0)
	eq(t, strings.Join(e.f.turns, ","), "t")
}

func TestADeletedBotsOwedDeliveryIsDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, bot := range []ports.BotID{"owed-gone", "owed-kept"} {
		e.s.record(bot, entry{turn: "t-" + bot, w: write{kind: writeClosed, delivery: "failed", note: "n"}})
	}
	e.s.RetainBots([]ports.BotID{"owed-kept"})
	eq(t, e.s.Owes("owed-gone"), 0)
	eq(t, e.s.Owes("owed-kept"), 1)
}

func TestAnOwedDeliveryReadsAsUnknownToCallersThatOnlyNeedTheTurn(t *testing.T) {
	t.Parallel()
	run := "r"
	for _, c := range [][2]string{{"ok", "unknown"}, {"unverified", "unknown"}, {"unknown", "unknown"}, {"failed", "failed"}} {
		out, err := AsUnknown(ports.PromptOut{}, Uncommitted(&run, "t", "m", c[0], nil))
		eq(t, err, error(nil), c[0])
		eq(t, out.TurnID+"|"+out.MessageID+"|"+out.Delivery, "t|m|"+c[1], c[0])
	}
	other := ports.NewLcUncommitted("send_now_state_uncommitted", "r", "x", "y")
	_, err := AsUnknown(ports.PromptOut{}, other)
	eq(t, errors.Is(err, other), true, "別種的 503 不動")
	bad := &ports.LcError{Kind: ports.LcBad}
	_, err = AsUnknown(ports.PromptOut{}, bad)
	eq(t, errors.Is(err, bad), true)
}

func TestUncommittedSentFollowsTheSeenDelivery(t *testing.T) {
	t.Parallel()
	for d, want := range map[string]any{"ok": true, "unverified": true, "failed": false, "queued": false, "unknown": nil} {
		eq(t, Uncommitted(nil, "t", "m", d, nil).Body["sent"], want, d)
	}
	lc := Uncommitted(nil, "t", "m", "ok", errors.New("disk I/O error"))
	eq(t, lc.Body["detail"], any("disk I/O error"))
	eq(t, lc.Body["run_id"], any(nil))
}

func TestAnEmptyTurnIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	eq(t, errors.Is(e.s.Delivered(testCtx, "b", "", submitted()), ErrEmptyTurn), true)
	_, err := e.s.Closed(testCtx, "b", "", "failed", "n")
	eq(t, errors.Is(err, ErrEmptyTurn), true)
	eq(t, e.s.Owes("b"), 0, "零值不記帳")
}

func TestNewRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := New(Deps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func TestOwedSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(rustFile)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, s := range []string{runOfTurnSQL, convOfTurnSQL, `"UPDATE turns SET delivery=? WHERE id=?{only_pending}"`, `" AND delivery='pending'"`, SlotTakenNote, UncommittedError, uncommittedMsg} {
		if !strings.Contains(src, s) {
			t.Fatalf("與 Rust 原始碼不一致：%q", s)
		}
	}
	eq(t, setDeliverySQL+onlyPendingSQL, "UPDATE turns SET delivery=? WHERE id=? AND delivery='pending'")
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
