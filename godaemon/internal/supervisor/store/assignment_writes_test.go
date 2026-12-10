package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type rowState struct {
	Status, Error, NextAttemptAt, ResumeAt, TurnStatus, Result, FollowupID *string
	Attempts, QuotaRetries                                                 int64
}

func stateOf(t *testing.T, s *db.CoreStore, id string) rowState {
	t.Helper()
	var st rowState
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT status, error, next_attempt_at, resume_at, turn_status, result, followup_assignment_id, attempts, quota_retries FROM supervisor_assignments WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var status string
		if err := rows.Scan(&status, &st.Error, &st.NextAttemptAt, &st.ResumeAt, &st.TurnStatus, &st.Result, &st.FollowupID, &st.Attempts, &st.QuotaRetries); err != nil {
			return err
		}
		st.Status = &status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

type inboxWriteFails struct {
	db.CoreConn
}

func (f inboxWriteFails) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, "INTO supervisor_inbox") {
		return nil, errors.New("disk I/O error")
	}
	return f.CoreConn.ExecContext(ctx, query, args...)
}

func TestAFailedNotificationRollsTheWholeSettleBack(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "f1", "delivered", 1)
	rowWith(t, s, "f2", "delivered", 1)
	rowWith(t, s, "f3", "quota_blocked", 1)
	ok := "done"
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := SettleAndNotifyOn(ctx, inboxWriteFails{q}, "f1", "completed", true, &ok, nil, "k-f1", "assignment_completed", map[string]any{})
		return err
	}); err == nil {
		t.Fatal("the inbox write must fail")
	}
	if st := stateOf(t, s, "f1"); *st.Status != "delivered" || st.TurnStatus != nil || st.Result != nil {
		t.Fatalf("settle half-written: %+v", st)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := ParkQuotaBlockedOn(ctx, inboxWriteFails{q}, "f2", "2026-12-10T00:00:00.000Z", "quota", "k-f2", map[string]any{})
		return err
	}); err == nil {
		t.Fatal("the inbox write must fail")
	}
	if st := stateOf(t, s, "f2"); *st.Status != "delivered" || st.ResumeAt != nil {
		t.Fatalf("park half-written: %+v", st)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := ResumeQuotaBlockedOn(ctx, inboxWriteFails{q}, "f3", "k-f3", map[string]any{})
		return err
	}); err == nil {
		t.Fatal("the inbox write must fail")
	}
	if st := stateOf(t, s, "f3"); *st.Status != "quota_blocked" || st.QuotaRetries != 0 {
		t.Fatalf("resume half-written: %+v", st)
	}
}

func TestASettledRowWithNoEventIsFoundBySweepUntilQueued(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "sw1", "awaiting_review", 1)
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE supervisor_assignments SET turn_status='completed' WHERE id='sw1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	swept, err := SettledWithoutEvent(ctx, s, 10)
	if err != nil || len(swept) != 1 || swept[0].ID != "sw1" {
		t.Fatalf("sweep = %+v, %v", swept, err)
	}
	if _, _, err := supervisorinbox.PushInbox(ctx, s, "k-sw1", "assignment_completed", ptr("sw1"), nil, nil, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	swept, err = SettledWithoutEvent(ctx, s, 10)
	if err != nil || len(swept) != 0 {
		t.Fatalf("once queued it is not swept again: %+v, %v", swept, err)
	}
}

func ptr(s string) *string { return &s }

func TestTheSweepLeavesOpenAndLegacyRowsAlone(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "sw2", "queued", 1)
	swept, err := SettledWithoutEvent(ctx, s, 10)
	if err != nil || len(swept) != 0 {
		t.Fatalf("an open row is not settled: %+v, %v", swept, err)
	}
}

func TestCancellingUnknownDeliveryKeepsTheEvidenceThatItMayBeRunning(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "cu1", "queued", 1)
	if _, err := MarkDelivered(ctx, s, "cu1", "t7", "unknown"); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, s, "cu1"); st != "unknown" {
		t.Fatalf("status = %q", st)
	}
	reason, evidence := "使用者改主意", "送達未知，沒有中止回合"
	got, err := Review(ctx, s, "cu1", "cancel", "AGM", "cli", &reason, &evidence, nil)
	if err != nil || got == nil || got.Status != "cancelled" || got.IsOpen() {
		t.Fatalf("cancel = %+v, %v", got, err)
	}
	if got.Delivery == nil || *got.Delivery != "unknown" || got.TurnID == nil || *got.TurnID != "t7" {
		t.Fatal("the decision must not rewrite delivery or lose the turn")
	}
	log, err := Reviews(ctx, s, "cu1")
	if err != nil || len(log) != 1 || !strings.Contains(log[0]["evidence"].(string), "沒有中止回合") {
		t.Fatalf("reviews = %v, %v", log, err)
	}
}

func TestEveryDecisionIsRecordedWithItsActorAndEvidence(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "ev1", "delivered", 1)
	ok := "ok"
	if _, err := SettleAndNotify(ctx, s, "ev1", "completed", true, &ok, nil, "k-ev1", "assignment_completed", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	reason, evidence := "測試通過", "commit abc123"
	if _, err := Review(ctx, s, "ev1", "accept", "AGM", "cli", &reason, &evidence, nil); err != nil {
		t.Fatal(err)
	}
	log, err := Reviews(ctx, s, "ev1")
	if err != nil || len(log) != 1 {
		t.Fatalf("reviews = %v, %v", log, err)
	}
	e := log[0]
	if e["decision"] != "accept" || e["from_status"] != "awaiting_review" || e["to_status"] != "completed" || e["actor"] != "AGM" || e["evidence"] != "commit abc123" {
		t.Fatalf("audit row = %v", e)
	}
}

func TestAmendReviewEvidenceOnlyWhenTheExpectedTextStillMatches(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "am1", "delivered", 1)
	reason := "r"
	if _, err := Review(ctx, s, "am1", "accept", "AGM", "cli", &reason, nil, nil); err != nil {
		t.Fatal(err)
	}
	log, _ := Reviews(ctx, s, "am1")
	id := log[0]["id"].(string)
	before := "wrong"
	after := "fixed"
	if moved, err := AmendReviewEvidence(ctx, s, id, &before, &after); err != nil || moved {
		t.Fatalf("a stale expectation must not overwrite: %v, %v", moved, err)
	}
	if moved, err := AmendReviewEvidence(ctx, s, id, nil, &after); err != nil || !moved {
		t.Fatalf("a NULL expectation matches a NULL evidence: %v, %v", moved, err)
	}
	log, _ = Reviews(ctx, s, "am1")
	if log[0]["evidence"] != "fixed" {
		t.Fatalf("evidence = %v", log[0]["evidence"])
	}
}

func TestHoldAndDeferOnlyTouchQueuedRows(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "h1", "queued", 1)
	rowWith(t, s, "h2", "delivered", 1)
	if err := Hold(ctx, s, "h1", "2026-12-10T00:00:00.000Z", "restart window"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "h1"); str(st.NextAttemptAt) != "2026-12-10T00:00:00.000Z" || st.Attempts != 0 {
		t.Fatalf("hold must not spend an attempt: %+v", st)
	}
	if err := Defer(ctx, s, "h1", "2026-12-11T00:00:00.000Z", "no run"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "h1"); st.Attempts != 1 || str(st.Error) != "no run" {
		t.Fatalf("defer spends an attempt: %+v", st)
	}
	if err := Hold(ctx, s, "h2", "2026-12-10T00:00:00.000Z", "x"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "h2"); st.NextAttemptAt != nil {
		t.Fatalf("hold touched a delivered row: %+v", st)
	}
}

func TestExtendQuotaBlockedCountsARetryAndKeepsTheStatus(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "e1", "quota_blocked", 1)
	rowWith(t, s, "e2", "queued", 1)
	if err := ExtendQuotaBlocked(ctx, s, "e1", "2026-12-12T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "e1"); *st.Status != "quota_blocked" || st.QuotaRetries != 1 || str(st.ResumeAt) != "2026-12-12T00:00:00.000Z" {
		t.Fatalf("extend = %+v", st)
	}
	if err := ExtendQuotaBlocked(ctx, s, "e2", "2026-12-12T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "e2"); st.QuotaRetries != 0 {
		t.Fatalf("extend touched a queued row: %+v", st)
	}
}

func TestQuotaBlockedAllListsOnlyTheParkedRows(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "qa1", "quota_blocked", 1)
	rowWith(t, s, "qa2", "queued", 1)
	rows, err := QuotaBlockedAll(ctx, s)
	if err != nil || len(rows) != 1 || rows[0].ID != "qa1" {
		t.Fatalf("quota blocked = %+v, %v", rows, err)
	}
}

func TestLinkFollowupPointsTheOldRowAtItsContinuation(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "lf1", "awaiting_review", 1)
	rowWith(t, s, "lf2", "queued", 1)
	if err := LinkFollowup(ctx, s, "lf1", "lf2"); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "lf1"); str(st.FollowupID) != "lf2" {
		t.Fatalf("followup = %q", str(st.FollowupID))
	}
}

func TestTheNewWritesMatchTheRustSourceVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"amendReviewEvidence":       amendReviewEvidence,
		"holdAssignment":            holdAssignment,
		"deferAssignment":           deferAssignment,
		"extendQuotaBlocked":        extendQuotaBlocked,
		"selectQuotaBlockedAll":     selectQuotaBlockedAll,
		"selectSettledWithoutEvent": selectSettledWithoutEvent,
		"selectReviews":             selectReviews,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}

func TestAFailedWriteNeverReportsAMove(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "nm1", "queued", 1)
	rowWith(t, s, "nm2", "delivered", 1)
	rowWith(t, s, "nm3", "quota_blocked", 1)
	rowWith(t, s, "nm4", "delivered", 1)
	ok := "done"
	var undeliverable bool
	var park, resume, settle Settled
	var errs [4]error
	errs[0] = s.Write(ctx, func(q db.CoreConn) error {
		var err error
		undeliverable, err = MarkUndeliverableOn(ctx, inboxWriteFails{q}, "nm1", "bot gone", "k-nm1", map[string]any{})
		return err
	})
	errs[1] = s.Write(ctx, func(q db.CoreConn) error {
		var err error
		park, err = ParkQuotaBlockedOn(ctx, inboxWriteFails{q}, "nm2", "2026-12-10T00:00:00.000Z", "quota", "k-nm2", map[string]any{})
		return err
	})
	errs[2] = s.Write(ctx, func(q db.CoreConn) error {
		var err error
		resume, err = ResumeQuotaBlockedOn(ctx, inboxWriteFails{q}, "nm3", "k-nm3", map[string]any{})
		return err
	})
	errs[3] = s.Write(ctx, func(q db.CoreConn) error {
		var err error
		settle, err = SettleAndNotifyOn(ctx, inboxWriteFails{q}, "nm4", "completed", true, &ok, nil, "k-nm4", "assignment_completed", map[string]any{})
		return err
	})
	for i, err := range errs {
		if err == nil {
			t.Fatalf("case %d: the inbox write must fail", i)
		}
	}
	if undeliverable || park.Moved || resume.Moved || settle.Moved {
		t.Fatalf("a failed write reported a move: undeliverable=%v park=%+v resume=%+v settle=%+v", undeliverable, park, resume, settle)
	}
	if st := stateOf(t, s, "nm1"); *st.Status != "queued" {
		t.Fatalf("nm1 = %q", *st.Status)
	}
	if st := stateOf(t, s, "nm3"); *st.Status != "quota_blocked" {
		t.Fatalf("nm3 = %q", *st.Status)
	}
}

func TestAFailedPublicWriteReturnsNoMove(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "pm1", "queued", 1)
	moved, err := MarkUndeliverable(ctx, s, "pm1", "x", "k-pm1", nil)
	if err != nil || !moved {
		t.Fatalf("baseline = %v, %v", moved, err)
	}
	rowWith(t, s, "pm2", "queued", 1)
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := MarkUndeliverableOn(ctx, inboxWriteFails{q}, "pm2", "x", "k-pm2", nil)
		return err
	}); err == nil {
		t.Fatal("must fail")
	}
	if st := stateOf(t, s, "pm2"); *st.Status != "queued" {
		t.Fatalf("pm2 = %q", *st.Status)
	}
}
