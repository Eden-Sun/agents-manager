package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
)

func rowWith(t *testing.T, s *db.CoreStore, id, status string, expectsReview int) {
	t.Helper()
	ctx := context.Background()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, expects_review, created_at, updated_at) VALUES (?, 'AGM', 'bot1', ?, 'x', ?, ?, 't', 't')`, id, "crid-"+id, status, expectsReview)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func statusOf(t *testing.T, s *db.CoreStore, id string) string {
	t.Helper()
	var out string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT status FROM supervisor_assignments WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func inboxKinds(t *testing.T, s *db.CoreStore, assignmentID string) []string {
	t.Helper()
	var out []string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT kind FROM supervisor_inbox WHERE assignment_id=? ORDER BY rowid", assignmentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out = append(out, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTransitionSQLMatchesTheRustStoreVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"markDelivered":            markDelivered,
		"markUndeliverableFields":  markUndeliverableFields,
		"blockStaleQueueFields":    blockStaleQueueFields,
		"selectTargetBot":          selectTargetBot,
		"selectTargetAndTurn":      selectTargetAndTurn,
		"selectSettleRow":          selectSettleRow,
		"settleAndNotify":          settleAndNotify,
		"landOnAwaitingReview":     landOnAwaitingReview,
		"parkQuotaBlocked":         parkQuotaBlocked,
		"resumeQuotaBlockedFields": resumeQuotaBlockedFields,
		"reviewWithFollowupStatus": reviewWithFollowupStatus,
		"reviewFields":             reviewFields,
		"insertReview":             insertReview,
		"selectFollowupByCRID":     selectFollowupByCRID,
		"insertFollowup":           insertFollowup,
		"copyReviewRole":           copyReviewRole,
		"linkFollowup":             linkFollowup,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
	if !strings.Contains(rust, landOnCompletedUnlessReview) {
		t.Errorf("landOnCompletedUnlessReview is not the Rust text verbatim")
	}
}

func TestAMarkedDeliveryMovesOnlyAnExecutingRow(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "d1", "queued", 1)
	rowWith(t, s, "d2", "completed", 1)
	if moved, err := MarkDelivered(ctx, s, "d1", "turn-1", "ok"); err != nil || !moved {
		t.Fatalf("queued -> delivered = %v, %v", moved, err)
	}
	if got := statusOf(t, s, "d1"); got != "delivered" {
		t.Fatalf("status = %q", got)
	}
	if moved, _ := MarkDelivered(ctx, s, "d2", "turn-2", "ok"); moved {
		t.Fatal("a settled row must not be delivered again")
	}
	if got := statusOf(t, s, "d2"); got != "completed" {
		t.Fatalf("a late delivery revived a settled row: %q", got)
	}
}

func TestAnUnknownDeliveryIsNotFoldedIntoDelivered(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "u1", "queued", 1)
	if moved, err := MarkDelivered(ctx, s, "u1", "turn-u", "unknown"); err != nil || !moved {
		t.Fatalf("mark unknown = %v, %v", moved, err)
	}
	if got := statusOf(t, s, "u1"); got != "unknown" {
		t.Fatalf("status = %q, want unknown", got)
	}
}

func TestANoticeClosesItselfWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "n1", "delivered", 0)
	ok := "好"
	got, err := SettleAndNotify(ctx, s, "n1", "completed", true, &ok, nil, "k-n1", "assignment_completed", map[string]any{})
	if err != nil || !got.Moved || !got.EventNew {
		t.Fatalf("settle = %+v, %v", got, err)
	}
	if st := statusOf(t, s, "n1"); st != "completed" {
		t.Fatalf("a notice needs no review, status = %q", st)
	}
	kinds := inboxKinds(t, s, "n1")
	if len(kinds) != 1 || kinds[0] != "assignment_noticed" {
		t.Fatalf("inbox = %v", kinds)
	}
}

func TestAFailedNoticeStillWaitsForAGM(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "n2", "delivered", 0)
	bad := "boom"
	if _, err := SettleAndNotify(ctx, s, "n2", "failed", true, nil, &bad, "k-n2", "assignment_failed", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, s, "n2"); st != "awaiting_review" {
		t.Fatalf("a failure waits for AGM: status = %q", st)
	}
}

func TestATaskStillWaitsForAcceptance(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "t1", "delivered", 1)
	ok := "done"
	if _, err := SettleAndNotify(ctx, s, "t1", "completed", true, &ok, nil, "k-t1", "assignment_completed", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, s, "t1"); st != "awaiting_review" {
		t.Fatalf("a task waits for acceptance: status = %q", st)
	}
}

func TestSettlingTwiceMovesNothingAndQueuesOneEvent(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "s1", "delivered", 1)
	first, err := SettleAndNotify(ctx, s, "s1", "completed", true, nil, nil, "k-s1", "assignment_completed", map[string]any{})
	if err != nil || !first.Moved {
		t.Fatalf("first settle = %+v, %v", first, err)
	}
	second, err := SettleAndNotify(ctx, s, "s1", "completed", true, nil, nil, "k-s1-again", "assignment_completed", map[string]any{})
	if err != nil || second.Moved || second.EventNew {
		t.Fatalf("second settle = %+v, %v", second, err)
	}
	if kinds := inboxKinds(t, s, "s1"); len(kinds) != 1 {
		t.Fatalf("inbox = %v, want one event", kinds)
	}
}

func TestACancelledRowIsNotResurrectedByALateSettle(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "c1", "cancelled", 1)
	got, err := SettleAndNotify(ctx, s, "c1", "completed", true, nil, nil, "k-c1", "assignment_completed", map[string]any{})
	if err != nil || got.Moved || got.EventNew {
		t.Fatalf("late settle = %+v, %v", got, err)
	}
	if st := statusOf(t, s, "c1"); st != "cancelled" {
		t.Fatalf("status = %q", st)
	}
	if kinds := inboxKinds(t, s, "c1"); len(kinds) != 0 {
		t.Fatalf("a cancelled row must not queue a stale completion: %v", kinds)
	}
}

func TestAQuotaBlockParksThenResumesAndEachNoticeLandsOnce(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "q1", "delivered", 1)
	park, err := ParkQuotaBlocked(ctx, s, "q1", "2026-12-10T00:00:00.000Z", "quota", "k-park", map[string]any{})
	if err != nil || !park.Moved || !park.EventNew {
		t.Fatalf("park = %+v, %v", park, err)
	}
	again, err := ParkQuotaBlocked(ctx, s, "q1", "2026-12-10T00:00:00.000Z", "quota", "k-park-again", map[string]any{})
	if err != nil || again.Moved || again.EventNew {
		t.Fatalf("parking twice must not wake AGM twice: %+v, %v", again, err)
	}
	res, err := ResumeQuotaBlocked(ctx, s, "q1", "k-resume", map[string]any{})
	if err != nil || !res.Moved || !res.EventNew {
		t.Fatalf("resume = %+v, %v", res, err)
	}
	if st := statusOf(t, s, "q1"); st != "queued" {
		t.Fatalf("status = %q, want queued", st)
	}
	if kinds := inboxKinds(t, s, "q1"); len(kinds) != 2 || kinds[0] != "assignment_quota_blocked" || kinds[1] != "assignment_quota_resumed" {
		t.Fatalf("inbox = %v", kinds)
	}
}

func TestASettledRowGetsNoStaleQuotaResume(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "q2", "completed", 1)
	res, err := ResumeQuotaBlocked(ctx, s, "q2", "k-stale", map[string]any{})
	if err != nil || res.Moved || res.EventNew {
		t.Fatalf("stale resume = %+v, %v", res, err)
	}
	if kinds := inboxKinds(t, s, "q2"); len(kinds) != 0 {
		t.Fatalf("inbox = %v", kinds)
	}
}

func TestMarkUndeliverableBlocksOnlyAQueuedRow(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "m1", "queued", 1)
	rowWith(t, s, "m2", "delivered", 1)
	if moved, err := MarkUndeliverable(ctx, s, "m1", "bot gone", "k-m1", map[string]any{}); err != nil || !moved {
		t.Fatalf("queued -> blocked = %v, %v", moved, err)
	}
	if moved, _ := MarkUndeliverable(ctx, s, "m2", "bot gone", "k-m2", map[string]any{}); moved {
		t.Fatal("only a queued row is undeliverable")
	}
	if st := statusOf(t, s, "m2"); st != "delivered" {
		t.Fatalf("status = %q", st)
	}
}

func TestReviewRefusesASecondDecisionOnASettledRow(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "r1", "awaiting_review", 1)
	reason := "looks good"
	got, err := Review(ctx, s, "r1", "accept", "AGM", "test", &reason, nil, nil)
	if err != nil || got == nil || got.Status != "completed" {
		t.Fatalf("accept = %+v, %v", got, err)
	}
	again, err := Review(ctx, s, "r1", "fail", "AGM", "test", nil, nil, nil)
	if err != nil || again != nil {
		t.Fatalf("second decision must be refused: %+v, %v", again, err)
	}
	if st := statusOf(t, s, "r1"); st != "completed" {
		t.Fatalf("status = %q", st)
	}
}

func TestAFollowupIsANewLinkedAssignmentAndKeepsTheNoticeness(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "p1", "awaiting_review", 0)
	spec := &FollowupSpec{TargetBotID: "bot1", ClientRequestID: "fu-1", Text: "redo", Ownership: []string{"daemon/src"}}
	got, err := ReviewWithFollowup(ctx, s, "p1", "awaiting_review", "followup", "AGM", "test", nil, nil, spec)
	if err != nil || got == nil {
		t.Fatalf("followup = %+v, %v", got, err)
	}
	if got.Updated.Status != "superseded" || got.Followup == nil || got.Followup.Status != "queued" {
		t.Fatalf("parent %q, followup %+v", got.Updated.Status, got.Followup)
	}
	if got.Followup.FollowUpOf == nil || *got.Followup.FollowUpOf != "p1" || got.Followup.ExpectsReview != 0 {
		t.Fatalf("continuation must link to the parent and keep expects_review: %+v", got.Followup)
	}
	if got.Updated.FollowupAssignmentID == nil || *got.Updated.FollowupAssignmentID != got.Followup.ID {
		t.Fatal("the parent must point at its continuation")
	}
}

func TestAFollowupIDOwnedByAnotherRowIsRefusedAndRollsBack(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "p2", "awaiting_review", 1)
	rowWith(t, s, "other", "queued", 1)
	spec := &FollowupSpec{TargetBotID: "bot1", ClientRequestID: "crid-other", Text: "x"}
	_, err := ReviewWithFollowup(ctx, s, "p2", "awaiting_review", "followup", "AGM", "test", nil, nil, spec)
	var taken *FollowupIDTaken
	if !errors.As(err, &taken) {
		t.Fatalf("err = %v, want FollowupIDTaken", err)
	}
	if st := statusOf(t, s, "p2"); st != "awaiting_review" {
		t.Fatalf("a refused followup must roll the decision back: status = %q", st)
	}
}

func TestSixteenRacingResumesMoveTheRowOnce(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "race-q", "quota_blocked", 1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	moved := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := ResumeQuotaBlocked(ctx, s, "race-q", "k-race", map[string]any{})
			if err != nil {
				t.Error(err)
				return
			}
			if r.Moved {
				mu.Lock()
				moved++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if moved != 1 {
		t.Fatalf("moved %d times, want exactly 1", moved)
	}
	if kinds := inboxKinds(t, s, "race-q"); len(kinds) != 1 {
		t.Fatalf("inbox = %v, want one resumed event", kinds)
	}
}

func TestSixteenRacingFollowupsCreateExactlyOneContinuation(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "race-p", "awaiting_review", 1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	decided := 0
	ids := map[string]bool{}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spec := &FollowupSpec{TargetBotID: "bot1", ClientRequestID: "race-fu", Text: "redo"}
			d, err := ReviewWithFollowup(ctx, s, "race-p", "awaiting_review", "followup", "AGM", "test", nil, nil, spec)
			if err != nil {
				t.Error(err)
				return
			}
			if d != nil {
				mu.Lock()
				decided++
				ids[d.Followup.ID] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if decided != 1 || len(ids) != 1 {
		t.Fatalf("decided %d times with %d continuations, want exactly one of each", decided, len(ids))
	}
}

func TestSixteenRacingSetStatusOnOnlyOneApplies(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "race-s", "queued", 1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	applied := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var r assignmentstate.Result
			if err := s.Write(ctx, func(q db.CoreConn) error {
				var err error
				r, err = assignmentstate.SetStatusOn(ctx, q, "race-s", assignmentstate.Queued, assignmentstate.Delivered, "race")
				return err
			}); err != nil {
				t.Error(err)
				return
			}
			if r.Outcome == assignmentstate.Applied {
				mu.Lock()
				applied++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if applied != 1 {
		t.Fatalf("applied %d times, want exactly 1", applied)
	}
}
