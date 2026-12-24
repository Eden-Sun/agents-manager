package schedules

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const baseSeed = `INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/p1','p1','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','2026-01-01T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','2026-01-01T00:00:00.000Z');`

func seedSchedule(t *testing.T, store *db.CoreStore, id string) *Schedule {
	t.Helper()
	now := "2026-12-01T00:00:00.000Z"
	next := "2026-12-02T09:00:00.000Z"
	s := &Schedule{ID: id, ProjectID: "p1", BotID: "b1", Name: "排程", Prompt: "請整理進度", Mode: "daily", TZ: "UTC",
		SpecJSON: `{"mode":"daily","time":"09:00"}`, NextDue: &next, Enabled: 1, Generation: 1, Notify: "failure",
		RetryCount: 0, RetryIntervalMins: 3, RetryDeadlineMins: 15, CreatedAt: now, UpdatedAt: now}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return InsertSchedule(context.Background(), q, s)
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func seedOccurrence(t *testing.T, store *db.CoreStore, s *Schedule, id string) *Occurrence {
	t.Helper()
	now := "2026-12-02T09:00:00.000Z"
	o := &Occurrence{ID: id, ScheduleID: s.ID, Source: "scheduled", ScheduledFor: now, Generation: s.Generation, BotID: s.BotID,
		Prompt: s.Prompt, Status: "pending", AttemptNo: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return InsertOccurrence(context.Background(), q, o)
	}); err != nil {
		t.Fatal(err)
	}
	return o
}

func exec(t *testing.T, store *db.CoreStore, query string, args ...any) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func queue(t *testing.T, store *db.CoreStore, occ, turn string) {
	t.Helper()
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', turn_id=?, conversation_id='c1' WHERE id=?", turn, occ)
}

func insertTurn(t *testing.T, store *db.CoreStore, id, status, delivery string, stop *string) {
	t.Helper()
	exec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, stop_reason, created_at) VALUES (?,'c1','web',?,?,?,'2026-12-02T09:00:00.000Z')", id, status, delivery, stop)
}

func insertReply(t *testing.T, store *db.CoreStore, id, turn, content string) {
	t.Helper()
	exec(t, store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,'c1',?,'assistant',?,'transcript','2026-12-02T09:00:00.000Z')", id, turn, content)
}

func getOcc(t *testing.T, store *db.CoreStore, id string) *Occurrence {
	t.Helper()
	var o *Occurrence
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		o, err = GetOccurrence(context.Background(), q, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if o == nil {
		t.Fatalf("occurrence %s 不存在", id)
	}
	return o
}

func getSched(t *testing.T, store *db.CoreStore, id string) *Schedule {
	t.Helper()
	var s *Schedule
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		s, err = GetSchedule(context.Background(), q, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func settleAt(t *testing.T, store *db.CoreStore, now string) []Transition {
	t.Helper()
	ts, err := Settle(context.Background(), store, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func ptr(s string) *string { return &s }

func TestUnknownOutcomePausesScheduleInSameStep(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "failed", "unknown", nil)
	queue(t, store, "o1", "t1")
	ts := settleAt(t, store, "2026-12-02T09:01:00.000Z")
	if len(ts) != 1 || ts[0].Status != "unknown" {
		t.Fatalf("transitions = %+v", ts)
	}
	if o := getOcc(t, store, "o1"); o.Status != "unknown" {
		t.Fatalf("occurrence status = %s", o.Status)
	}
	if got := getSched(t, store, "s1"); got.Enabled != 0 {
		t.Fatalf("enabled = %d，同一步應暫停", got.Enabled)
	}
	if again := settleAt(t, store, "2026-12-02T09:02:00.000Z"); len(again) != 0 {
		t.Fatalf("第二次 settle 應無轉移：%+v", again)
	}
}

func TestTurnCutShortByLimitIsNotSuccessEvenWhenSummaryDone(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "completed", "ok", ptr("max_calls"))
	insertReply(t, store, "m1", "t1", "已完成步驟 1–3，剩下步驟 4，回覆 continue 可接著做。")
	queue(t, store, "o1", "t1")
	ts := settleAt(t, store, "2026-12-02T09:01:00.000Z")
	if len(ts) != 1 || ts[0].Status != "failed" {
		t.Fatalf("transitions = %+v，上限截斷的摘要不是任務結果", ts)
	}
	var outcome string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT outcome FROM schedule_attempts WHERE occurrence_id = 'o1'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&outcome)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" {
		t.Fatalf("attempt outcome = %q", outcome)
	}
	o := getOcc(t, store, "o1")
	if o.Error == nil || !strings.Contains(*o.Error, "未完成") {
		t.Fatalf("error = %v", o.Error)
	}
}

func TestRetriesKeepEvidenceObeyDeadlineAndNeverRepeatRefusals(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=2 WHERE id='s1'")
	s.RetryCount = 2
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "completed", "ok", nil)
	insertReply(t, store, "m1", "t1", "操作失敗 password=synthetic-secret")
	queue(t, store, "o1", "t1")
	const now = "2026-12-02T09:01:00.000Z"
	ts := settleAt(t, store, now)
	if len(ts) != 1 || ts[0].Outcome != "failed" {
		t.Fatalf("transitions = %+v", ts)
	}
	o := getOcc(t, store, "o1")
	if o.Status != "pending" || o.AttemptNo != 2 || o.NextRetryAt == nil {
		t.Fatalf("重試應回 pending、attempt 2、有 next_retry_at：%+v", o)
	}
	if o.OutcomeSummary == nil || strings.Contains(*o.OutcomeSummary, "synthetic-secret") {
		t.Fatalf("摘要不得洩漏憑證：%v", o.OutcomeSummary)
	}
	if again := settleAt(t, store, now); len(again) != 0 {
		t.Fatalf("pending 不該再被 settle：%+v", again)
	}
	var attempt *string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT turn_id FROM schedule_attempts WHERE occurrence_id='o1' AND attempt_no=1")
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&attempt)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if attempt == nil || *attempt != "t1" {
		t.Fatalf("attempt 1 應保留 turn t1：%v", attempt)
	}
	for _, outcome := range []string{"refused", "unknown", "success"} {
		if RetryAt(s, o, outcome, now) != nil {
			t.Fatalf("outcome %s 不得重試", outcome)
		}
	}
	over := *o
	over.AttemptNo = 3
	if RetryAt(s, &over, "failed", now) != nil {
		t.Fatal("超過 retry_count 不得重試")
	}
	first := *o
	first.AttemptNo = 1
	if RetryAt(s, &first, "failed", "2026-12-02T09:00:00.000Z") == nil {
		t.Fatal("到期後 3 分鐘內的重試應排定")
	}
	if RetryAt(s, &first, "failed", "2026-12-02T09:12:00.000Z") == nil {
		t.Fatal("正好 12 分鐘的重試（截止 15 分內）應排定")
	}
	if RetryAt(s, &first, "failed", "2026-12-02T09:13:00.000Z") != nil {
		t.Fatal("重試時間超過截止（due+15 分）不得排定")
	}
}

func TestRefusalIsPersistedWithoutRetryEvenWithRetryEnabled(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=5 WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	insertTurn(t, store, "t1", "completed", "ok", nil)
	insertReply(t, store, "m1", "t1", "無法協助這個要求")
	queue(t, store, "o1", "t1")
	ts := settleAt(t, store, "2026-12-02T09:01:00.000Z")
	if len(ts) != 1 || ts[0].Outcome != "refused" {
		t.Fatalf("transitions = %+v", ts)
	}
	o := getOcc(t, store, "o1")
	if o.Status != "done" || o.NextRetryAt != nil {
		t.Fatalf("occurrence = %+v", o)
	}
	if ts[0].ClearAfter {
		t.Fatal("refused 不得觸發跑完清空")
	}
}

func TestWantsNoticeFollowsNotifySetting(t *testing.T) {
	for _, outcome := range []string{"failed", "refused", "unknown"} {
		if !WantsNotice("failure", outcome) {
			t.Fatalf("failure 設定應通知 %s", outcome)
		}
	}
	if WantsNotice("failure", "success") {
		t.Fatal("failure 設定不通知成功")
	}
	if !WantsNotice("all", "success") {
		t.Fatal("all 設定應通知成功")
	}
	if WantsNotice("none", "failed") {
		t.Fatal("none 設定不通知")
	}
}

func TestParseCodeAcceptsOnlySPlusDigits(t *testing.T) {
	if n, ok := ParseCode("S12"); !ok || n != 12 {
		t.Fatalf("S12 = %d %v", n, ok)
	}
	if n, ok := ParseCode("s3"); !ok || n != 3 {
		t.Fatalf("s3 = %d %v", n, ok)
	}
	for _, bad := range []string{"S", "S0", "S-1", "S1a", "12", "01HZ", "SS1", "S1234567890"} {
		if _, ok := ParseCode(bad); ok {
			t.Fatalf("%q 不該是代號", bad)
		}
	}
}

func TestScheduleCodesIncreaseNeverRecycleAndResolve(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	seedSchedule(t, store, "sa")
	seedSchedule(t, store, "sb")
	ctx := context.Background()
	var got *Schedule
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		got, err = GetSchedule(ctx, q, "sa")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got.Code() != "S1" {
		t.Fatalf("sa code = %s", got.Code())
	}
	if err := store.Read(func(q db.CoreConn) error {
		id, err := ResolveKey(ctx, q, "S2")
		if err != nil {
			return err
		}
		if id != "sb" {
			t.Fatalf("S2 → %s，應為 sb", id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	exec(t, store, "UPDATE schedules SET deleted_at='2026-12-03T00:00:00.000Z' WHERE id='sb'")
	seedSchedule(t, store, "sc")
	if c := getSched(t, store, "sc"); c.Code() != "S3" {
		t.Fatalf("刪除不回收代號，sc 應為 S3，實得 %s", c.Code())
	}
}

func TestOccurrenceViewExposesTurnStartErrorWithoutChangingIt(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	seedOccurrence(t, store, s, "o1")
	reason := "remote grok hooks file is not a safe regular file: AM_GROK_UNTRUSTED"
	exec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, awaits_start, start_error) VALUES ('t1','c1','web','queued','pending','2026-12-02T09:00:00.000Z',1,?)", reason)
	queue(t, store, "o1", "t1")
	ctx := context.Background()
	var o *Occurrence
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		o, err = GetOccurrence(ctx, q, "o1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(func(q db.CoreConn) error {
		v, err := OccurrenceView(ctx, q, o)
		if err != nil {
			return err
		}
		if v["turn_start_error"] != reason || v["turn_awaits_start"] != int64(1) {
			t.Fatalf("view = %v", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	o.TurnID = nil
	if err := store.Read(func(q db.CoreConn) error {
		v, err := OccurrenceView(ctx, q, o)
		if err != nil {
			return err
		}
		if v["turn_start_error"] != nil || v["turn_awaits_start"] != nil {
			t.Fatalf("無 turn 時應為 null：%v", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDurationSumsAttemptsAndReportsRunningSince(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET retry_count=1 WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	ctx := context.Background()
	view := func() map[string]any {
		var v map[string]any
		if err := store.Read(func(q db.CoreConn) error {
			o, err := GetOccurrence(ctx, q, "o1")
			if err != nil {
				return err
			}
			v, err = OccurrenceView(ctx, q, o)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := view()
	if v["duration_ms"] != nil || v["running_since"] != nil || v["started_at"] != nil {
		t.Fatalf("尚未開始：%v", v)
	}
	const t0 = "2026-11-09T01:00:00.000Z"
	exec(t, store, "UPDATE schedule_occurrences SET status='queued', first_started_at=?, attempt_started_at=?, turn_id='t1', conversation_id='c1' WHERE id='o1'", t0, t0)
	insertTurn(t, store, "t1", "failed", "ok", nil)
	settleAt(t, store, "2026-11-09T01:01:00.000Z")
	v = view()
	attempts := v["attempts"].([]map[string]any)
	if attempts[0]["duration_ms"] != int64(60_000) || v["duration_ms"] != int64(60_000) {
		t.Fatalf("重試等待不算：%v", v)
	}
	if v["running_since"] != nil {
		t.Fatalf("等待重試中不在執行：%v", v["running_since"])
	}
	if v["started_at"] != t0 {
		t.Fatalf("first_started_at 不得被重試覆蓋：%v", v["started_at"])
	}
}

func seedOccurrenceAt(t *testing.T, store *db.CoreStore, s *Schedule, id, at string) *Occurrence {
	t.Helper()
	o := &Occurrence{ID: id, ScheduleID: s.ID, Source: "scheduled", ScheduledFor: at, Generation: s.Generation, BotID: s.BotID,
		Prompt: s.Prompt, Status: "pending", AttemptNo: 1, CreatedAt: at, UpdatedAt: at}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return InsertOccurrence(context.Background(), q, o)
	}); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestDryRunUnknownPausesTheRealScheduleAndSaysSoEvenWhenNoticeIsNone(t *testing.T) {
	store, _ := testdb.ShadowStore(t, baseSeed)
	s := seedSchedule(t, store, "s1")
	exec(t, store, "UPDATE schedules SET notify='none' WHERE id='s1'")
	seedOccurrence(t, store, s, "o1")
	exec(t, store, "UPDATE schedule_occurrences SET source='dry_run' WHERE id='o1'")
	insertTurn(t, store, "t1", "failed", "unknown", nil)
	queue(t, store, "o1", "t1")
	ts := settleAt(t, store, "2026-12-02T09:01:00.000Z")
	if len(ts) != 1 || ts[0].Outcome != "unknown" {
		t.Fatalf("transitions = %+v", ts)
	}
	if got := getSched(t, store, "s1"); got.Enabled != 0 {
		t.Fatalf("enabled = %d，試跑 unknown 仍要暫停正式排程", got.Enabled)
	}
	if !WantsNotice(ts[0].Notify, ts[0].Outcome) {
		t.Fatalf("試跑 unknown 暫停了正式排程，必須通知：notify=%q", ts[0].Notify)
	}
	if ts[0].Error == nil || !strings.Contains(*ts[0].Error, "暫停正式排程") {
		t.Fatalf("通知要講明為什麼暫停：%v", ts[0].Error)
	}
}
