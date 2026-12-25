package schedules

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeHost struct {
	mu          sync.Mutex
	panicPane   bool
	lock        *portstest.FakeBotLock
	maint       *portstest.FakeMaintenancePort
	events      []string
	notices     []Transition
	unavailable []string
	revoked     []string
	published   []string
	turns       []string
	kicks       []string
	flushes     []string
	dispatched  []string
	restarts    []string
	deferSpawn  bool
	deferred    []func(ctx context.Context)
}

func newFakeHost() *fakeHost {
	return &fakeHost{lock: portstest.NewFakeBotLock(), maint: &portstest.FakeMaintenancePort{}}
}

func (h *fakeHost) BotLock() ports.BotLock             { return h.lock }
func (h *fakeHost) Maintenance() ports.MaintenancePort { return h.maint }
func (h *fakeHost) OutcomeModel() schedcore.Model      { return nil }
func (h *fakeHost) Emit(_ context.Context, kind string, _ map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, kind)
}
func (h *fakeHost) PushNotice(_ context.Context, t Transition) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notices = append(h.notices, t)
}
func (h *fakeHost) PushBotUnavailable(_ context.Context, _ Schedule, occID, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unavailable = append(h.unavailable, occID+":"+reason)
}
func (h *fakeHost) PaneText(_ string, prompt string) (string, bool) {
	if h.panicPane {
		panic("pane text boom")
	}
	return prompt, strings.TrimSpace(prompt) == ""
}
func (h *fakeHost) RestartIdle(_ context.Context, botID string) (string, error) {
	h.restarts = append(h.restarts, botID)
	return "run-new", nil
}
func (h *fakeHost) AnnounceRevoked(_ context.Context, turnID string, _ lcq.Revoked) {
	h.revoked = append(h.revoked, turnID)
}
func (h *fakeHost) PublishPrompt(_ context.Context, _, msgID string) {
	h.published = append(h.published, msgID)
}
func (h *fakeHost) EmitTurn(_ context.Context, turnID string) { h.turns = append(h.turns, turnID) }
func (h *fakeHost) Kick(botID string)                         { h.kicks = append(h.kicks, botID) }
func (h *fakeHost) KickPaced(botID string)                    { h.kicks = append(h.kicks, botID) }
func (h *fakeHost) ScheduleFlush(botID string)                { h.flushes = append(h.flushes, botID) }
func (h *fakeHost) Dispatch(_ context.Context, occID string) {
	h.dispatched = append(h.dispatched, occID)
}
func (h *fakeHost) Spawn(_ string, fn func(ctx context.Context)) {
	if h.deferSpawn {
		h.deferred = append(h.deferred, fn)
		return
	}
	fn(context.Background())
}

func newRunner(t *testing.T, seed string) (*Runner, *db.CoreStore, *fakeHost) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	h := newFakeHost()
	return NewRunner(store, h), store, h
}

func insertRun(t *testing.T, store *db.CoreStore, id, state string) {
	t.Helper()
	exec(t, store, "INSERT INTO runs (id, bot_id, state, started_at) VALUES (?, 'b1', ?, '2026-12-01T00:00:00.000Z')", id, state)
}

func scalarStr(t *testing.T, store *db.CoreStore, query string, args ...any) string {
	t.Helper()
	var out string
	if err := store.Read(func(q db.CoreConn) error {
		found, err := scanOne(context.Background(), q, query, args, &out)
		if err != nil {
			return err
		}
		if !found {
			t.Fatalf("查無資料：%s", query)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func scalarInt(t *testing.T, store *db.CoreStore, query string, args ...any) int64 {
	t.Helper()
	var out int64
	if err := store.Read(func(q db.CoreConn) error {
		return scanCount(context.Background(), q, &out, query, args...)
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func enqueue(t *testing.T, r *Runner, occ string) bool {
	t.Helper()
	ok, err := r.Enqueue(context.Background(), occ)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestEnqueueWaitsWhileBotIsStoppingAndCreatesNoTurn(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertRun(t, store, "r1", "stopping")
	if enqueue(t, r, "o1") {
		t.Fatal("stopping 時不應綁定 turn")
	}
	o := getOcc(t, store, "o1")
	if o.Status != "pending" || o.WaitingReason == nil || *o.WaitingReason != "stopping" {
		t.Fatalf("occurrence = %+v", o)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM turns WHERE conversation_id = 'c1'"); n != 0 {
		t.Fatalf("turns = %d", n)
	}
}

func TestEnqueueDoesNotOverwriteATurnTheUserAlreadyQueued(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertRun(t, store, "r1", "running")
	insertTurn(t, store, "mine", "queued", "pending", nil)
	if enqueue(t, r, "o1") {
		t.Fatal("已有排隊時不應綁定")
	}
	o := getOcc(t, store, "o1")
	if o.WaitingReason == nil || *o.WaitingReason != "bot_busy" {
		t.Fatalf("waiting = %v", o.WaitingReason)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id = 'mine'"); got != "queued" {
		t.Fatalf("使用者的排隊被動到：%s", got)
	}
}

func TestEnqueueBindsTurnAndMessageInOneStep(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	if !enqueue(t, r, "o1") {
		t.Fatal("應綁定")
	}
	o := getOcc(t, store, "o1")
	if o.Status != "queued" || o.TurnID == nil || o.ConversationID == nil {
		t.Fatalf("occurrence = %+v", o)
	}
	if awaits := scalarInt(t, store, "SELECT awaits_start FROM turns WHERE id = ?", *o.TurnID); awaits != 1 {
		t.Fatalf("沒有 run：awaits_start 應為 1，實得 %d", awaits)
	}
	if relay := scalarStr(t, store, "SELECT relay_from FROM messages WHERE turn_id = ? AND role = 'user'", *o.TurnID); relay != "daemon" {
		t.Fatalf("relay_from = %s", relay)
	}
	if len(h.kicks) != 1 || len(h.flushes) != 1 || len(h.published) != 1 || len(h.turns) != 1 {
		t.Fatalf("host calls kicks=%v flushes=%v published=%v turns=%v", h.kicks, h.flushes, h.published, h.turns)
	}
}

func TestMaterializeTwiceFromStaleSnapshotCreatesOneOccurrence(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	past := "2026-12-02T08:59:00.000Z"
	exec(t, store, "UPDATE schedules SET next_due = ? WHERE id = 's1'", past)
	s.NextDue = &past
	now := "2026-12-02T09:00:00.000Z"
	if err := r.Materialize(context.Background(), *s, now); err != nil {
		t.Fatal(err)
	}
	if err := r.Materialize(context.Background(), *s, now); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = 's1'"); n != 1 {
		t.Fatalf("occurrence = %d", n)
	}
}

func seedInterval(t *testing.T, store *db.CoreStore) *Schedule {
	t.Helper()
	s := seedSchedule(t, store, "s1")
	spec := `{"mode":"interval","every_secs":60,"anchor":"2026-10-17T12:00:00.123456789Z"}`
	due := "2026-10-17T12:01:00.123Z"
	exec(t, store, "UPDATE schedules SET mode='interval', spec_json=?, next_due=? WHERE id='s1'", spec, due)
	s.Mode, s.SpecJSON, s.NextDue = "interval", spec, &due
	return s
}

func listDueAt(t *testing.T, store *db.CoreStore, now string) []Schedule {
	t.Helper()
	var out []Schedule
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		out, err = ListDue(context.Background(), q, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIntervalMaterializeAdvancesPastAMillisecondDueWithSubmillisecondAnchor(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedInterval(t, store)
	if len(listDueAt(t, store, "2026-10-17T12:01:00.122Z")) != 0 {
		t.Fatal("到期前 1 毫秒不可列為到期")
	}
	listed := listDueAt(t, store, "2026-10-17T12:01:00.123Z")
	if len(listed) != 1 {
		t.Fatal("到期毫秒應列為到期")
	}
	if err := r.Materialize(context.Background(), listed[0], "2026-10-17T12:01:00.123Z"); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT next_due FROM schedules WHERE id = ?", s.ID); got != "2026-10-17T12:02:00.123Z" {
		t.Fatalf("next_due = %s", got)
	}
	if len(listDueAt(t, store, "2026-10-17T12:01:00.124Z")) != 0 {
		t.Fatal("推進後不應再到期")
	}
}

func TestIntervalPendingOccurrenceMergesOnTheNextDueWithoutRepeatingDue(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedInterval(t, store)
	due := "2026-10-17T12:01:00.123Z"
	if err := r.Materialize(context.Background(), *s, due); err != nil {
		t.Fatal(err)
	}
	next := getSched(t, store, "s1")
	if err := r.Materialize(context.Background(), *next, *next.NextDue); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id = 's1'"); n != 1 {
		t.Fatalf("occurrence = %d", n)
	}
	if m := scalarInt(t, store, "SELECT merged_count FROM schedule_occurrences WHERE schedule_id = 's1'"); m != 1 {
		t.Fatalf("merged_count = %d", m)
	}
}

func TestFailedIntervalOccurrenceDoesNotRetryTheSameMillisecondDue(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedInterval(t, store)
	due := "2026-10-17T12:01:00.123Z"
	if err := r.Materialize(context.Background(), *s, due); err != nil {
		t.Fatal(err)
	}
	occ := scalarStr(t, store, "SELECT id FROM schedule_occurrences WHERE schedule_id = 's1'")
	exec(t, store, "UPDATE schedule_occurrences SET status='failed', updated_at=? WHERE id=?", due, occ)
	if len(listDueAt(t, store, "2026-10-17T12:01:20.123Z")) != 0 {
		t.Fatal("下一輪不能再次列出剛失敗 occurrence 的 due")
	}
}

func TestExpireQueuedRetriesRevokesRetriesPastDeadlineAndBudget(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=1 WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "queued", "pending", nil)
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', attempt_no=2, turn_id='t1', scheduled_for='2020-01-01T00:00:00.000Z' WHERE id='o1'")
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE turns SET status='in_flight' WHERE id='t1'")
		if err == nil {
			t.Fatal("排隊中的重試不得被領走（claim 觸發器）")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='t1'"); got != "queued" {
		t.Fatalf("turn = %s", got)
	}
	if err := r.expireQueuedRetries(context.Background(), "2026-12-02T09:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='t1'"); got != "failed" {
		t.Fatalf("超過截止：turn = %s", got)
	}
	o := getOcc(t, store, "o1")
	if o.Status != "failed" || o.Outcome == nil || *o.Outcome != "failed" {
		t.Fatalf("occurrence = %+v", o)
	}
	if len(h.revoked) != 1 || len(h.notices) != 1 || h.notices[0].Status != "failed" {
		t.Fatalf("revoked=%v notices=%+v", h.revoked, h.notices)
	}

	insertTurn(t, store, "t2", "queued", "pending", nil)
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', attempt_no=2, turn_id='t2', scheduled_for=?, status='queued' WHERE id='o1'", "2026-12-02T08:59:00.000Z")
	exec(t, store, "UPDATE schedules SET retry_count=0 WHERE id='s1'")
	if err := r.expireQueuedRetries(context.Background(), "2026-12-02T09:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='t2'"); got != "failed" {
		t.Fatalf("重試次數縮減：turn = %s", got)
	}
}

func TestDueRetryBindsANewTurnAndKeepsThePriorAttemptLink(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=1 WHERE id='s1'")
	now := db.Now()
	seedOccurrenceAt(t, store, s, "o1", now)
	insertTurn(t, store, "old", "failed", "ok", nil)
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', turn_id='old', conversation_id='c1' WHERE id='o1'")
	if _, err := Settle(context.Background(), store, now, nil); err != nil {
		t.Fatal(err)
	}
	exec(t, store, "UPDATE schedule_occurrences SET next_retry_at=? WHERE id='o1'", now)
	if !enqueue(t, r, "o1") {
		t.Fatal("到期的重試應綁定")
	}
	o := getOcc(t, store, "o1")
	if o.TurnID == nil || *o.TurnID == "old" || o.AttemptNo != 2 || o.NextRetryAt != nil {
		t.Fatalf("occurrence = %+v", o)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id='old'"); got != "failed" {
		t.Fatalf("舊 turn = %s", got)
	}
	if got := scalarStr(t, store, "SELECT turn_id FROM schedule_attempts WHERE occurrence_id='o1' AND attempt_no=1"); got != "old" {
		t.Fatalf("attempt 1 turn = %s", got)
	}
}

func TestEachOccurrenceKeepsTheBotAndModelItStartedWith(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE bots SET model='model-a', effort='high' WHERE id='b1'")
	seedOccurrence(t, store, s, "o1")
	if !enqueue(t, r, "o1") {
		t.Fatal("應綁定")
	}
	first := getOcc(t, store, "o1")
	view := func(id string) map[string]any {
		var v map[string]any
		if err := store.Read(func(q db.CoreConn) error {
			o, err := GetOccurrence(context.Background(), q, id)
			if err != nil {
				return err
			}
			v, err = OccurrenceView(context.Background(), q, o)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := view("o1")
	runner := v["runner"].(map[string]any)
	if runner["model"] != "model-a" || runner["effort"] != "high" || runner["source"] != "bot" || runner["bot_name"] != "b1" {
		t.Fatalf("runner = %v", runner)
	}
	exec(t, store, "UPDATE turns SET status='failed', delivery='ok' WHERE id=?", *first.TurnID)
	if _, err := Settle(context.Background(), store, db.Now(), nil); err != nil {
		t.Fatal(err)
	}
	exec(t, store, "UPDATE bots SET model='model-b', effort='low', name='renamed' WHERE id='b1'")
	seedOccurrenceAt(t, store, s, "o2", "2026-12-02T09:05:00.000Z")
	if !enqueue(t, r, "o2") {
		t.Fatal("第二次應綁定")
	}
	old := view("o1")
	if old["runner"].(map[string]any)["model"] != "model-a" {
		t.Fatalf("舊紀錄被現值覆蓋：%v", old["runner"])
	}
	nu := view("o2")["runner"].(map[string]any)
	if nu["model"] != "model-b" || nu["bot_name"] != "renamed" {
		t.Fatalf("新紀錄 runner = %v", nu)
	}
	exec(t, store, "UPDATE schedule_occurrences SET runner_json = NULL WHERE id='o1'")
	if view("o1")["runner"] != nil {
		t.Fatal("舊紀錄沒有快照就是 null，不用現值冒充")
	}
}

func TestUnavailableBotWaitsOnceAndDoesNotCreateATurn(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	exec(t, store, "UPDATE bots SET deleted_at='2026-12-02T00:00:00.000Z' WHERE id='b1'")
	if enqueue(t, r, "o1") {
		t.Fatal("不合格的 Bot 不得綁定")
	}
	if enqueue(t, r, "o1") {
		t.Fatal("第二次也不得綁定")
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE schedule_id='s1' AND status='pending' AND waiting_reason='bot_unavailable'"); n != 1 {
		t.Fatalf("waiting bot_unavailable = %d", n)
	}
	if n := scalarInt(t, store, "SELECT COUNT(*) FROM turns"); n != 0 {
		t.Fatalf("turns = %d", n)
	}
	if len(h.unavailable) != 2 {
		t.Fatalf("scheduled_for 已過 5 分，每次 enqueue 都會發起推播請求（去重在 Host 端）：%v", h.unavailable)
	}
}

func TestIsBotUnavailableOverdueChecksFiveMinsAndSlotRange(t *testing.T) {
	fixed := `{"mode":"daily","time":"09:00","slots":[]}`
	const at = "2026-11-10T09:00:00Z"
	if IsBotUnavailableOverdue(at, fixed, "UTC", "2026-11-10T09:04:59Z") {
		t.Fatal("未滿 5 分不算逾時")
	}
	if !IsBotUnavailableOverdue(at, fixed, "UTC", "2026-11-10T09:05:00Z") {
		t.Fatal("滿 5 分應逾時")
	}
	ranged := `{"mode":"daily","time":"08:00","slots":[{"time":"08:00","label":"早班","until":"09:00"}]}`
	const drawn = "2026-11-10T08:10:00Z"
	if IsBotUnavailableOverdue(drawn, ranged, "UTC", "2026-11-10T08:15:00Z") {
		t.Fatal("區間內未到區間尾不算逾時")
	}
	if IsBotUnavailableOverdue(drawn, ranged, "UTC", "2026-11-10T08:59:59Z") {
		t.Fatal("區間內 08:59:59 不算逾時")
	}
	if !IsBotUnavailableOverdue(drawn, ranged, "UTC", "2026-11-10T09:00:00Z") {
		t.Fatal("區間尾 09:00 應逾時")
	}
	short := `{"mode":"daily","time":"08:58","slots":[{"time":"08:58","label":"短區間","until":"09:00"}]}`
	if IsBotUnavailableOverdue("2026-11-10T08:59:00Z", short, "UTC", "2026-11-10T09:01:00Z") {
		t.Fatal("短區間 09:01 不算逾時")
	}
	if !IsBotUnavailableOverdue("2026-11-10T08:59:00Z", short, "UTC", "2026-11-10T09:04:00Z") {
		t.Fatal("短區間 09:04 應逾時")
	}
}

func TestBotUnavailableReasonDiagnostics(t *testing.T) {
	_, store, _ := newRunner(t, baseSeed)
	reason := func(bot, project string) string {
		var out string
		if err := store.Read(func(q db.CoreConn) error {
			out = BotUnavailableReason(context.Background(), q, bot, project)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := reason("b1", "non-existent-proj"); got != "bot 已換專案" {
		t.Fatalf("換專案：%s", got)
	}
	if got := reason("fake-bot-id", "p1"); got != "bot 不存在" {
		t.Fatalf("不存在：%s", got)
	}
	exec(t, store, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('del','p1','del','claude','tok','2026-01-01T00:00:00.000Z','2026-12-01T00:00:00.000Z')")
	if got := reason("del", "p1"); got != "bot 已刪除" {
		t.Fatalf("已刪除：%s", got)
	}
	exec(t, store, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id) VALUES ('child','p1','child','claude','tok','2026-01-01T00:00:00.000Z','b1')")
	if got := reason("child", "p1"); got != "bot 為子代理" {
		t.Fatalf("子代理：%s", got)
	}
}

func TestOnlyDoneClearsTheBotConversation(t *testing.T) {
	mk := func(status string, clearAfter bool) Transition {
		outcome := "unknown"
		if status == "done" {
			outcome = "success"
		}
		return Transition{Status: status, ClearAfter: clearAfter, Outcome: outcome}
	}
	if !ShouldClearAfter(mk("done", true)) {
		t.Fatal("done 且勾了應清空")
	}
	if ShouldClearAfter(mk("done", false)) {
		t.Fatal("沒勾就不清")
	}
	for _, status := range []string{"failed", "unknown", "cancelled"} {
		if ShouldClearAfter(mk(status, true)) {
			t.Fatalf("%s 留著", status)
		}
	}
}

func TestClearBotAfterRestartsARunningBotOnlyWhenIdle(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	insertRun(t, store, "r1", "running")
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET clear_after=1 WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "completed", "ok", nil)
	insertReply(t, store, "m1", "t1", "已完成")
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', turn_id='t1', conversation_id='c1' WHERE id='o1'")
	ts, err := Settle(context.Background(), store, "2026-12-02T09:01:00.000Z", nil)
	if err != nil || len(ts) != 1 || !ShouldClearAfter(ts[0]) {
		t.Fatalf("settle = %+v %v", ts, err)
	}
	run, err := r.ClearBotAfter(context.Background(), "b1")
	if err != nil || run != "run-new" || len(h.restarts) != 1 {
		t.Fatalf("clear = %q %v restarts=%v", run, err, h.restarts)
	}
}

func TestClearDoesNotStartABotThatIsNotRunning(t *testing.T) {
	r, _, h := newRunner(t, baseSeed)
	run, err := r.ClearBotAfter(context.Background(), "b1")
	if err != nil || run != "" || len(h.restarts) != 0 {
		t.Fatalf("沒在跑就不替它啟動：run=%q err=%v restarts=%v", run, err, h.restarts)
	}
}

func TestClearWaitsWhenTheBotHasAnotherQueuedTurnOrSchedule(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	insertRun(t, store, "r1", "running")
	insertTurn(t, store, "q", "queued", "pending", nil)
	if run, _ := r.ClearBotAfter(context.Background(), "b1"); run != "" {
		t.Fatal("有排隊回合時不重啟")
	}
	exec(t, store, "UPDATE turns SET status='failed', delivery='failed' WHERE id='q'")
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	if run, _ := r.ClearBotAfter(context.Background(), "b1"); run != "" {
		t.Fatal("有未結束的排程時不重啟")
	}
	if len(h.restarts) != 0 {
		t.Fatalf("restarts = %v", h.restarts)
	}
}

func TestTickMaterializesDueScheduleAndQueuesItWhenBotIsFree(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET next_due='2026-12-02T08:59:00.000Z' WHERE id='s1'")
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	o := scalarStr(t, store, "SELECT status FROM schedule_occurrences WHERE schedule_id='s1'")
	if o != "queued" {
		t.Fatalf("occurrence status = %s", o)
	}
	if len(h.kicks) == 0 {
		t.Fatalf("沒有執行中的 run：應 kick，實得 %v", h.kicks)
	}
	if !strings.Contains(strings.Join(h.events, ","), "schedules_changed") {
		t.Fatalf("events = %v", h.events)
	}
}

func TestDeleteWithdrawsAQueuedTurnBeforeItIsSent(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	if !enqueue(t, r, "o1") {
		t.Fatal("應綁定")
	}
	turn := getOcc(t, store, "o1").TurnID
	var wd *Withdrawn
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		var err error
		wd, err = WithdrawOpenTx(context.Background(), q, "s1", "排程已刪除", db.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if wd == nil || wd.TurnID != *turn {
		t.Fatalf("withdrawn = %+v", wd)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id = ?", *turn); got != "failed" {
		t.Fatalf("未送出的排隊要撤回：turn = %s", got)
	}
	if got := getOcc(t, store, "o1").Status; got != "cancelled" {
		t.Fatalf("occurrence = %s", got)
	}
}

func TestDisableDoesNotTouchATurnThatIsAlreadyInFlight(t *testing.T) {
	r, store, _ := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	if !enqueue(t, r, "o1") {
		t.Fatal("應綁定")
	}
	turn := *getOcc(t, store, "o1").TurnID
	exec(t, store, "UPDATE turns SET status='in_flight' WHERE id=?", turn)
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		wd, err := WithdrawOpenTx(context.Background(), q, "s1", "排程已停用", db.Now())
		if wd != nil {
			t.Fatalf("已送出的回合不得撤回：%+v", wd)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := scalarStr(t, store, "SELECT status FROM turns WHERE id = ?", turn); got != "in_flight" {
		t.Fatalf("turn = %s", got)
	}
	if got := getOcc(t, store, "o1").Status; got != "queued" {
		t.Fatalf("occurrence 應維持 queued 等結算：%s", got)
	}
}

func TestRetryTimestampsCompareAsInstants(t *testing.T) {
	if tsCmp("2026-12-02T09:00:00Z", "2026-12-02T09:00:00.000Z") != 0 {
		t.Fatal("same instant in two spellings must compare equal")
	}
	if tsCmp("2026-12-02T09:00:00.500Z", "2026-12-02T09:00:00.100Z") <= 0 {
		t.Fatal("sub-second order must hold")
	}
	if tsCmp("2026-12-02T17:00:00+08:00", "2026-12-02T09:00:00.000Z") != 0 {
		t.Fatal("offset spelling of the same instant must compare equal")
	}
}

func TestABusyBotWaitsAndIsNotRestarted(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertRun(t, store, "r1", "running")
	exec(t, store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c1','r1','web','in_flight','pending','2026-12-02T08:59:00.000Z')")
	if !enqueue(t, r, "o1") {
		t.Fatal("busy bot: occurrence should bind a turn that waits for idle")
	}
	if len(h.restarts) != 0 {
		t.Fatalf("busy bot must not be restarted: %v", h.restarts)
	}
	o := getOcc(t, store, "o1")
	if o.Status != "queued" || o.TurnID == nil {
		t.Fatalf("turn should queue behind the in-flight one: status=%s turn=%v", o.Status, o.TurnID)
	}
	if got := scalarInt(t, store, "SELECT awaits_start FROM turns WHERE id = ?", *o.TurnID); got != 0 {
		t.Fatalf("busy run is not starting, awaits_start=%d", got)
	}
}

func TestPanicInsideEnqueueReleasesTheBotLock(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	h.panicPane = true
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("PaneText panic should propagate")
			}
		}()
		_, _ = r.EnqueueNow(context.Background(), "o1")
	}()
	g, ok := h.lock.TryLockBot("b1")
	if !ok {
		t.Fatal("bot lock leaked after a panic inside enqueue")
	}
	g.Unlock()
}

func TestADueScheduleStartsABotThatOnlyHasMessagesLeftFromACrash(t *testing.T) {
	r, store, h := newRunner(t, baseSeed)
	seedSchedule(t, store, "s1")
	insertRun(t, store, "dead", "exited")
	for _, id := range []string{"B", "C"} {
		insertTurn(t, store, id, "queued", "pending", nil)
		exec(t, store, "UPDATE turns SET awaits_start=1, queue_class='user' WHERE id=?", id)
	}
	tick := func(kicks int, why string) {
		t.Helper()
		if err := r.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.kicks) != kicks {
			t.Fatal(why, h.kicks)
		}
	}
	exec(t, store, "UPDATE schedules SET next_due='2099-01-01T00:00:00.000Z' WHERE id='s1'")
	tick(0, "nothing is due: nothing starts by itself")
	exec(t, store, "UPDATE schedules SET next_due='2026-12-02T08:59:00.000Z' WHERE id='s1'")
	tick(1, "one start")
	occ := func() string {
		return scalarStr(t, store, "SELECT status || '/' || IFNULL(waiting_reason,'-') FROM schedule_occurrences WHERE schedule_id='s1'")
	}
	insertRun(t, store, "r2", "running")
	for _, id := range []string{"B", "C"} {
		tick(1, "the bot is up")
		if occ() != "pending/bot_busy" {
			t.Fatal("the waiting messages go first", occ())
		}
		exec(t, store, "UPDATE turns SET status='in_flight', run_id='r2' WHERE id=?", id)
		exec(t, store, "UPDATE turns SET status='completed' WHERE id=?", id)
	}
	tick(1, "still one start")
	if occ() != "queued/-" {
		t.Fatal(occ())
	}
}

func TestADueScheduleDoesNotStartABotForAnythingElseInItsWay(t *testing.T) {
	waiting := "UPDATE turns SET awaits_start=1 WHERE id='B'"
	for name, setup := range map[string][]string{
		"an ordinary queued message too": {waiting, "INSERT INTO turns (id, conversation_id, origin, status, delivery, queue_class, awaits_idle, created_at) VALUES ('X','c1','web','queued','pending','relay',1,'2026-12-01T00:00:00.000Z')"},
		"a run that is up":               {waiting, "INSERT INTO runs (id, bot_id, state, started_at) VALUES ('up','b1','running','t')"},
		"a disabled schedule":            {waiting, "UPDATE schedules SET enabled=0"},
		"a retry that is not due":        {waiting, "UPDATE schedule_occurrences SET attempt_no=2, next_retry_at='2099-01-01T00:00:00.000Z', waiting_reason='bot_busy'"},
	} {
		t.Run(name, func(t *testing.T) {
			r, store, h := newRunner(t, baseSeed)
			seedOccurrence(t, store, seedSchedule(t, store, "s1"), "o1")
			insertTurn(t, store, "B", "queued", "pending", nil)
			exec(t, store, "UPDATE schedules SET next_due='2099-01-01T00:00:00.000Z'")
			for _, stmt := range setup {
				exec(t, store, stmt)
			}
			if err := r.Tick(context.Background()); err != nil || len(h.kicks) != 0 {
				t.Fatal(err, h.kicks)
			}
		})
	}
}
