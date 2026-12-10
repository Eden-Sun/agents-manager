package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func fStore(t *testing.T) (*db.CoreStore, context.Context) {
	t.Helper()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	return s, ctx
}

func fInsert(t *testing.T, ctx context.Context, s *db.CoreStore, bot, crid, text string, review bool, followUpOf *string) *Assignment {
	t.Helper()
	a, err := InsertAssignmentLinked(ctx, s, NewAssignment{TargetBotID: bot, ClientRequest: crid, Text: text, FollowUpOf: followUpOf, ExpectsReview: review})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func fRow(t *testing.T, s *db.CoreStore, id string) Assignment {
	t.Helper()
	var a *Assignment
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByID(context.Background(), q, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if a == nil {
		t.Fatalf("assignment %s missing", id)
	}
	return *a
}

func fDeliver(t *testing.T, ctx context.Context, s *db.CoreStore, id, turn, delivery string) {
	t.Helper()
	if _, err := MarkDelivered(ctx, s, id, turn, delivery); err != nil {
		t.Fatal(err)
	}
}

func fSettle(t *testing.T, ctx context.Context, s *db.CoreStore, id, turnStatus string, result, errMsg *string, key, kind string, payload map[string]any) Settled {
	t.Helper()
	got, err := SettleAndNotify(ctx, s, id, turnStatus, true, result, errMsg, key, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func fCount(t *testing.T, fn func() (int64, error)) int64 {
	t.Helper()
	n, err := fn()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func fPendingKinds(t *testing.T, ctx context.Context, s *db.CoreStore) []InboxRow {
	t.Helper()
	rows, err := PendingInbox(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func hasKind(rows []InboxRow, kind string) bool {
	return slices.ContainsFunc(rows, func(r InboxRow) bool { return r.Kind == kind })
}

func fSpec(crid, text string) *FollowupSpec {
	return &FollowupSpec{TargetBotID: "bot1", ClientRequestID: crid, Text: text}
}

func TestADecidedAssignmentIsNotRevivedByALateDelivery(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	for _, decided := range []string{"cancelled", "completed", "failed", "superseded"} {
		a := fInsert(t, ctx, s, "bot1", "req-"+decided, "x", true, nil)
		execStore(t, s, `UPDATE supervisor_assignments SET status=? WHERE id=?`, decided, a.ID)
		moved, err := MarkDelivered(ctx, s, a.ID, "t-late", "ok")
		if err != nil || moved {
			t.Fatalf("%s: a late delivery must not be written: %v, %v", decided, moved, err)
		}
		after := fRow(t, s, a.ID)
		if after.Status != decided {
			t.Fatalf("%s: status = %s", decided, after.Status)
		}
		if after.TurnID != nil {
			t.Fatalf("%s: the turn must not be bound: %s", decided, *after.TurnID)
		}
	}
}

func TestAnAssignmentStillInFlightRecordsItsDelivery(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	for _, from := range assignmentstate.InFlight {
		a := fInsert(t, ctx, s, "bot1", "req-"+from, "x", true, nil)
		execStore(t, s, `UPDATE supervisor_assignments SET status=? WHERE id=?`, from, a.ID)
		moved, err := MarkDelivered(ctx, s, a.ID, "t-1", "ok")
		if err != nil || !moved {
			t.Fatalf("%s must be recorded: %v, %v", from, moved, err)
		}
		if st := fRow(t, s, a.ID).Status; st != "delivered" {
			t.Fatalf("%s: status = %s", from, st)
		}
	}
}

func TestASecondDecisionOnASettledAssignmentIsRefused(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "req-twice", "x", true, nil)
	first, err := Review(ctx, s, a.ID, "accept", "AGM", "cli", strPtr("好了"), nil, nil)
	if err != nil || first == nil {
		t.Fatalf("the first decision lands: %+v, %v", first, err)
	}
	again, err := Review(ctx, s, a.ID, "fail", "AGM", "cli", strPtr("反悔"), nil, nil)
	if err != nil || again != nil {
		t.Fatalf("a settled row refuses a second decision: %+v, %v", again, err)
	}
	after := fRow(t, s, a.ID)
	if after.Status != "completed" {
		t.Fatalf("status = %s", after.Status)
	}
	if after.ReviewReason == nil || *after.ReviewReason != "好了" {
		t.Fatalf("the reason is not overwritten: %v", after.ReviewReason)
	}
}

func TestANoticeClosesItselfWhenTheTurnEnds(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "notice-1", "收到，進 idle", false, nil)
	if !a.IsNotice() {
		t.Fatal("expects_review=false is a notice")
	}
	fDeliver(t, ctx, s, a.ID, "t1", "ok")
	if got := fSettle(t, ctx, s, a.ID, "completed", strPtr("好"), nil, "k1", "assignment_completed", map[string]any{}); !got.Moved {
		t.Fatalf("settle = %+v", got)
	}
	after := fRow(t, s, a.ID)
	if after.Status != "completed" || after.CompletedAt == nil {
		t.Fatalf("a notice needs no review: %s, completed_at %v", after.Status, after.CompletedAt)
	}
	if n := fCount(t, func() (int64, error) { return AwaitingReviewCount(ctx, s) }); n != 0 {
		t.Fatalf("awaiting review = %d", n)
	}
	ev := fPendingKinds(t, ctx, s)
	if len(ev) != 1 || ev[0].Kind != "assignment_noticed" {
		t.Fatalf("inbox = %+v", ev)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(ev[0].PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if v, ok := payload["needs_review"]; !ok || v != false {
		t.Fatalf("needs_review = %v (present %v)", v, ok)
	}
}

func TestANoticeThatFailedStillWaitsForAGM(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "notice-2", "看完即可", false, nil)
	fSettle(t, ctx, s, a.ID, "dispatch_failed", nil, strPtr("bot has no active run"), "k2", "assignment_failed", map[string]any{})
	if st := fRow(t, s, a.ID).Status; st != "awaiting_review" {
		t.Fatalf("status = %s", st)
	}
	if n := fCount(t, func() (int64, error) { return AwaitingReviewCount(ctx, s) }); n != 1 {
		t.Fatalf("awaiting review = %d", n)
	}
}

func TestAFinishedTurnWaitsForAcceptanceInsteadOfClosingItself(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "req-a", "改好那個 bug", true, nil)
	fDeliver(t, ctx, s, a.ID, "t1", "ok")
	got := fSettle(t, ctx, s, a.ID, "completed", strPtr("還在等編譯，等一下回報"), nil, "assignment_completed:a:t1", "assignment_completed", map[string]any{"result": "還在等編譯"})
	if got != (Settled{Moved: true, EventNew: true}) {
		t.Fatalf("settle = %+v", got)
	}
	row := fRow(t, s, a.ID)
	if row.Status != "awaiting_review" || !row.IsOpen() || row.IsExecuting() {
		t.Fatalf("still owed to the manager, nothing left for the daemon: %s open=%v executing=%v", row.Status, row.IsOpen(), row.IsExecuting())
	}
	if row.TurnStatus == nil || *row.TurnStatus != "completed" {
		t.Fatalf("the raw fact is kept: %v", row.TurnStatus)
	}
	if n := fCount(t, func() (int64, error) { return AwaitingReviewCount(ctx, s) }); n != 1 {
		t.Fatalf("awaiting review = %d", n)
	}
	open, err := OpenAssignments(ctx, s)
	if err != nil || len(open) != 0 {
		t.Fatalf("not on the controller's work list: %d, %v", len(open), err)
	}
	if u := unsettled(t, ctx, s); len(u) != 1 {
		t.Fatalf("but on the manager's: %d", len(u))
	}
	if _, err := Review(ctx, s, a.ID, "block", "AGM", "cli", strPtr("等編譯"), nil, nil); err != nil {
		t.Fatal(err)
	}
	row = fRow(t, s, a.ID)
	if row.Status != "blocked" || !row.IsOpen() {
		t.Fatalf("blocked = %s open=%v", row.Status, row.IsOpen())
	}
	if n := fCount(t, func() (int64, error) { return OpenAssignmentCount(ctx, s) }); n != 1 {
		t.Fatalf("open count = %d", n)
	}
}

func unsettled(t *testing.T, ctx context.Context, s *db.CoreStore) []Assignment {
	t.Helper()
	var out []Assignment
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = supervisorinbox.UnsettledAssignments(ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestADecidedAssignmentGetsNoStaleQuotaResumeNotification(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "req-race3", "做 A", true, nil)
	fDeliver(t, ctx, s, a.ID, "turn-race3", "ok")
	if _, err := ParkQuotaBlocked(ctx, s, a.ID, "2026-09-13T01:00:00Z", "撞到上限", "qb:race3", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if d, err := ReviewWithFollowup(ctx, s, a.ID, "quota_blocked", "cancel", "AGM", "cli", strPtr("改主意"), nil, nil); err != nil || d == nil {
		t.Fatalf("cancel lands first: %+v, %v", d, err)
	}
	resumed, err := ResumeQuotaBlocked(ctx, s, a.ID, "qr:race3", map[string]any{})
	if err != nil || resumed.Moved || resumed.EventNew {
		t.Fatalf("the guard holds and no event is born: %+v, %v", resumed, err)
	}
	if st := fRow(t, s, a.ID).Status; st != "cancelled" {
		t.Fatalf("status = %s", st)
	}
	if hasKind(fPendingKinds(t, ctx, s), "assignment_quota_resumed") {
		t.Fatal("a cancelled assignment must not tell AGM it was requeued")
	}
}

func TestParkingTwiceDoesNotWakeAGMTwice(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "job-2", "x", true, nil)
	first, err := ParkQuotaBlocked(ctx, s, a.ID, "2026-09-13T01:00:00Z", "撞到上限", "qb:2", map[string]any{})
	if err != nil || !first.EventNew {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := ParkQuotaBlocked(ctx, s, a.ID, "2026-09-13T01:00:00Z", "撞到上限", "qb:2", map[string]any{})
	if err != nil || again.EventNew || again.Moved {
		t.Fatalf("a replay neither notifies nor moves: %+v, %v", again, err)
	}
}

func TestAFollowUpIsANewAssignmentLinkedToTheOldOne(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	first := fInsert(t, ctx, s, "bot1", "req-1", "做 A", true, nil)
	fSettle(t, ctx, s, first.ID, "completed", strPtr("A 做了一半"), nil, "k1", "assignment_completed", map[string]any{})
	next := fInsert(t, ctx, s, "bot1", "req-1-follow", "把 A 做完", true, &first.ID)
	if err := LinkFollowup(ctx, s, first.ID, next.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Review(ctx, s, first.ID, "followup", "AGM", "cli", strPtr("還差一半"), nil, &next.ID); err != nil {
		t.Fatal(err)
	}
	old := fRow(t, s, first.ID)
	if old.Status != "superseded" || old.FollowupAssignmentID == nil || *old.FollowupAssignmentID != next.ID || old.IsOpen() {
		t.Fatalf("the original is closed and points at its continuation: %+v", old)
	}
	cont := fRow(t, s, next.ID)
	if cont.FollowUpOf == nil || *cont.FollowUpOf != first.ID || !cont.IsOpen() {
		t.Fatalf("the follow-up carries the work: %+v", cont)
	}
	if old.Text != "做 A" {
		t.Fatalf("the delivered words are never rewritten: %q", old.Text)
	}
}

func TestTwoConcurrentFollowupsOnOneParentCreateExactlyOneContinuation(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	parent := fInsert(t, ctx, s, "bot1", "req-p", "做 A", true, nil)
	fSettle(t, ctx, s, parent.ID, "completed", strPtr("做一半"), nil, "k", "assignment_completed", map[string]any{})
	first, err := ReviewWithFollowup(ctx, s, parent.ID, "awaiting_review", "followup", "AGM", "cli", strPtr("還差一半"), nil, fSpec("follow-A", "把 A 做完"))
	if err != nil || first == nil || first.Updated.Status != "superseded" || first.Followup == nil {
		t.Fatalf("the first decision wins with a continuation: %+v, %v", first, err)
	}
	child := first.Followup.ID
	second, err := ReviewWithFollowup(ctx, s, parent.ID, "awaiting_review", "followup", "AGM", "web", strPtr("我也覺得要續作"), nil, fSpec("follow-B", "另一份續作"))
	if err != nil || second != nil {
		t.Fatalf("the loser writes nothing at all: %+v, %v", second, err)
	}
	all, err := ListAssignments(ctx, s, 50)
	if err != nil || len(all) != 2 {
		t.Fatalf("one parent, one continuation: %d, %v", len(all), err)
	}
	if slices.ContainsFunc(all, func(a Assignment) bool { return a.ClientRequestID == "follow-B" }) {
		t.Fatal("the loser's row was never inserted")
	}
	if log, err := Reviews(ctx, s, parent.ID); err != nil || len(log) != 1 {
		t.Fatalf("no second audit entry: %d, %v", len(log), err)
	}
	if p := fRow(t, s, parent.ID); p.FollowupAssignmentID == nil || *p.FollowupAssignmentID != child {
		t.Fatalf("parent followup = %v", p.FollowupAssignmentID)
	}
	retry, err := ReviewWithFollowup(ctx, s, parent.ID, "superseded", "followup", "AGM", "cli", strPtr("重送"), nil, fSpec("follow-A", "把 A 做完"))
	if err != nil || retry == nil || retry.Followup == nil || retry.Followup.ID != child {
		t.Fatalf("a resend with the same crid gets the same continuation back: %+v, %v", retry, err)
	}
	if all, err := ListAssignments(ctx, s, 50); err != nil || len(all) != 2 {
		t.Fatalf("still two rows: %d, %v", len(all), err)
	}
}

func TestAFailedFollowupRollsBackAndLeavesNoOrphanQueuedRow(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	parent := fInsert(t, ctx, s, "bot1", "req-p", "做 A", true, nil)
	fSettle(t, ctx, s, parent.ID, "completed", strPtr("做一半"), nil, "k", "assignment_completed", map[string]any{})
	other := fInsert(t, ctx, s, "bot2", "taken-crid", "別人的工作", true, nil)
	_, err := ReviewWithFollowup(ctx, s, parent.ID, "awaiting_review", "followup", "AGM", "cli", strPtr("續作"), nil, fSpec("taken-crid", "把 A 做完"))
	var taken *FollowupIDTaken
	if !errors.As(err, &taken) || taken.AssignmentID != other.ID {
		t.Fatalf("adopting someone else's request id is refused with a named error: %v", err)
	}
	p := fRow(t, s, parent.ID)
	if p.Status != "awaiting_review" || p.ReviewDecision != nil || p.FollowupAssignmentID != nil {
		t.Fatalf("the parent was not superseded and no decision was recorded: %+v", p)
	}
	if log, err := Reviews(ctx, s, parent.ID); err != nil || len(log) != 0 {
		t.Fatalf("no audit row either: %d, %v", len(log), err)
	}
	all, err := ListAssignments(ctx, s, 50)
	if err != nil || len(all) != 2 {
		t.Fatalf("no orphan continuation: %d, %v", len(all), err)
	}
	if slices.ContainsFunc(all, func(a Assignment) bool { return a.FollowUpOf != nil }) {
		t.Fatal("a row points back at a parent")
	}
	if o := fRow(t, s, other.ID); o.Text != "別人的工作" {
		t.Fatalf("the other row is untouched: %q", o.Text)
	}
}

func TestAFollowupOfANoticeIsStillANotice(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	notice := fInsert(t, ctx, s, "bot1", "hello-1", "收到，進 idle", false, nil)
	task := fInsert(t, ctx, s, "bot1", "task-1", "做 A", true, nil)
	for _, c := range []struct {
		parent *Assignment
		crid   string
	}{{notice, "hello-1-r"}, {task, "task-1-r"}} {
		d, err := ReviewWithFollowup(ctx, s, c.parent.ID, "queued", "followup", "AGM", "cli", nil, nil, fSpec(c.crid, "再送一次"))
		if err != nil || d == nil || d.Followup == nil {
			t.Fatalf("%s: %+v, %v", c.crid, d, err)
		}
		if d.Followup.ExpectsReview != c.parent.ExpectsReview {
			t.Fatalf("%s: expects_review %d, parent %d", c.crid, d.Followup.ExpectsReview, c.parent.ExpectsReview)
		}
	}
}

func TestSettlingTwiceWithOneEventKeyMovesNothingAndQueuesOneEvent(t *testing.T) {
	t.Parallel()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", "req-c", "x", true, nil)
	fDeliver(t, ctx, s, a.ID, "t9", "ok")
	key := "assignment_completed:a:t9"
	first := fSettle(t, ctx, s, a.ID, "completed", strPtr("r"), nil, key, "assignment_completed", map[string]any{})
	again := fSettle(t, ctx, s, a.ID, "completed", strPtr("r"), nil, key, "assignment_completed", map[string]any{})
	if first != (Settled{Moved: true, EventNew: true}) || again != (Settled{}) {
		t.Fatalf("first %+v, again %+v", first, again)
	}
	if n := len(fPendingKinds(t, ctx, s)); n != 1 {
		t.Fatalf("pending = %d", n)
	}
}

func cancelThenLateSettle(t *testing.T, crid string, payload map[string]any) (*db.CoreStore, *Assignment, Settled) {
	t.Helper()
	s, ctx := fStore(t)
	a := fInsert(t, ctx, s, "bot1", crid, "做 A", true, nil)
	fDeliver(t, ctx, s, a.ID, "turn-"+crid, "ok")
	if st := fRow(t, s, a.ID).Status; st != "delivered" {
		t.Fatalf("status = %s", st)
	}
	d, err := ReviewWithFollowup(ctx, s, a.ID, "delivered", "cancel", "AGM", "cli", strPtr("改主意"), nil, nil)
	if err != nil || d == nil || d.Updated.Status != "cancelled" {
		t.Fatalf("cancel lands first: %+v, %v", d, err)
	}
	return s, a, fSettle(t, ctx, s, a.ID, "completed", strPtr("完成"), nil, "k-"+crid, "assignment_completed", payload)
}

func TestACancelledAssignmentIsNotResurrectedByALateSettle(t *testing.T) {
	t.Parallel()
	s, a, settled := cancelThenLateSettle(t, "req-race", map[string]any{})
	if settled.Moved {
		t.Fatal("the guard must hold")
	}
	row := fRow(t, s, a.ID)
	if row.Status != "cancelled" || row.ReviewDecision == nil || *row.ReviewDecision != "cancel" {
		t.Fatalf("the cancellation and its decision survive: %s %v", row.Status, row.ReviewDecision)
	}
}

func TestACancelledAssignmentGetsNoStaleCompletionNotification(t *testing.T) {
	t.Parallel()
	s, a, settled := cancelThenLateSettle(t, "req-race2", map[string]any{"needs_review": true})
	if settled.Moved || settled.EventNew {
		t.Fatalf("no move, no event: %+v", settled)
	}
	if kinds := inboxKinds(t, s, a.ID); len(kinds) != 0 {
		t.Fatalf("events = %v", kinds)
	}
}
