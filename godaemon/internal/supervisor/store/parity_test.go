package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func queryStrings(t *testing.T, s *db.CoreStore, stmt string, args ...any) []string {
	t.Helper()
	var out []string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func kickRequest(t *testing.T, ctx context.Context, s *db.CoreStore, commit string) ApprovalOutcome {
	t.Helper()
	out, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "agm-kick", Purpose: "rebuild", Scope: "release rebuild", TargetCommit: strPtr(commit), RequesterUnverified: true}, true)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func approvalStatuses(t *testing.T, s *db.CoreStore) []string {
	t.Helper()
	return queryStrings(t, s, `SELECT target_commit || ':' || status FROM supervisor_approvals ORDER BY rowid`)
}

func decide(t *testing.T, ctx context.Context, s *db.CoreStore, id, from, status string) Approval {
	t.Helper()
	d, err := DecideApprovalFrom(ctx, s, id, from, status, "AGM", nil, nil)
	if err != nil || d == nil {
		t.Fatalf("decide %s %s→%s = %+v, %v", id, from, status, d, err)
	}
	return d.Approval
}

func approvalCount(t *testing.T, ctx context.Context, s *db.CoreStore) int {
	t.Helper()
	all, err := Approvals(ctx, s, 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func insertRawPending(t *testing.T, s *db.CoreStore, at string, rows [][2]string) {
	t.Helper()
	for _, r := range rows {
		execStore(t, s, `INSERT INTO supervisor_approvals
               (id, supervisor_id, requester, requester_unverified, purpose, scope, target_commit, status, created_at, updated_at)
             VALUES (?,?, 'agm-kick', 1, 'rebuild', 'release rebuild', ?, 'pending', ?, ?)`, r[0], SupervisorID, r[1], at, at)
	}
}

func TestARepeatRequestSupersedesThePendingOneInsteadOfPilingUp(t *testing.T) {
	s, ctx := shadow(t)
	first := kickRequest(t, ctx, s, "c1")
	second := kickRequest(t, ctx, s, "c2")
	if !second.Created || second.Superseded == nil || *second.Superseded != first.Approval.ID {
		t.Fatalf("second = %+v", second)
	}
	if got := approvalStatuses(t, s); !reflect.DeepEqual(got, []string{"c1:superseded", "c2:pending"}) {
		t.Fatalf("statuses = %v", got)
	}
	open := queryStrings(t, s, `SELECT event_key FROM supervisor_inbox WHERE state='pending' ORDER BY created_at`)
	if !reflect.DeepEqual(open, []string{"approval:" + second.Approval.ID + ":requested"}) {
		t.Fatalf("open = %v", open)
	}
}

func TestSupersedingClosesARequestEventThatWasAlreadyDelivered(t *testing.T) {
	for _, state := range []string{"delivered", "gave_up"} {
		t.Run(state, func(t *testing.T) {
			s, ctx := shadow(t)
			first := kickRequest(t, ctx, s, "c1")
			firstKey := "approval:" + first.Approval.ID + ":requested"
			execStore(t, s, `UPDATE supervisor_inbox SET state=? WHERE event_key=?`, state, firstKey)
			second := kickRequest(t, ctx, s, "c2")
			if second.Superseded == nil || *second.Superseded != first.Approval.ID {
				t.Fatalf("second = %+v", second)
			}
			got := queryStrings(t, s, `SELECT state || ':' || COALESCE(acked_by, '') FROM supervisor_inbox WHERE event_key=?`, firstKey)
			if !reflect.DeepEqual(got, []string{"handled:daemon"}) {
				t.Fatalf("old event = %v", got)
			}
			open := queryStrings(t, s, `SELECT event_key FROM supervisor_inbox WHERE state!='handled'`)
			if !reflect.DeepEqual(open, []string{"approval:" + second.Approval.ID + ":requested"}) {
				t.Fatalf("open = %v", open)
			}
		})
	}
}

func TestDecidingAPendingApprovalClosesTheInboxEventThatAskedForTheDecision(t *testing.T) {
	s, ctx := shadow(t)
	for _, c := range []struct {
		status    string
		delivered bool
	}{{"revoked", false}, {"denied", true}, {"approved", false}} {
		a := kickRequest(t, ctx, s, "c-"+c.status).Approval
		key := "approval:" + a.ID + ":requested"
		if c.delivered {
			execStore(t, s, `UPDATE supervisor_inbox SET state='delivered' WHERE event_key=?`, key)
		}
		decide(t, ctx, s, a.ID, "pending", c.status)
		if st := inboxState(t, s, key); st != "handled" {
			t.Fatalf("%s: event state = %s", c.status, st)
		}
	}
	b := kickRequest(t, ctx, s, "c-other").Approval
	decide(t, ctx, s, b.ID, "pending", "approved")
	if open := queryStrings(t, s, `SELECT id FROM supervisor_inbox WHERE state!='handled'`); len(open) != 0 {
		t.Fatalf("open = %v", open)
	}
}

func TestApprovalsWrittenInTheSameMillisecondAreListedInWriteOrder(t *testing.T) {
	s, _ := shadow(t)
	insertRawPending(t, s, "2026-09-24T03:00:00.000Z", [][2]string{{"01ZZZZZZZZZZZZZZZZZZZZZZZZ", "first"}, {"01AAAAAAAAAAAAAAAAAAAAAAAA", "second"}})
	if got := approvalStatuses(t, s); !reflect.DeepEqual(got, []string{"first:pending", "second:pending"}) {
		t.Fatalf("statuses = %v", got)
	}
}

func TestTheAutoSupersedePicksTheLastWrittenPendingNotTheLargerULID(t *testing.T) {
	s, ctx := shadow(t)
	insertRawPending(t, s, "2026-09-24T05:00:00.000Z", [][2]string{{"01ZZZZZZZZZZZZZZZZZZZZZZZZ", "older"}, {"01AAAAAAAAAAAAAAAAAAAAAAAA", "newer"}})
	out := kickRequest(t, ctx, s, "this-round")
	if out.Superseded == nil || *out.Superseded != "01AAAAAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("superseded = %v", out.Superseded)
	}
	byID := map[string]string{}
	for _, row := range queryStrings(t, s, `SELECT id || '=' || status FROM supervisor_approvals`) {
		k, v, _ := strings.Cut(row, "=")
		byID[k] = v
	}
	if byID["01AAAAAAAAAAAAAAAAAAAAAAAA"] != "superseded" || byID["01ZZZZZZZZZZZZZZZZZZZZZZZZ"] != "pending" || byID[out.Approval.ID] != "pending" {
		t.Fatalf("statuses = %v", byID)
	}
}

func TestFourRoundsLeaveExactlyOnePendingApproval(t *testing.T) {
	s, ctx := shadow(t)
	for _, c := range []string{"c1", "c2", "c3", "c4"} {
		kickRequest(t, ctx, s, c)
	}
	rows := approvalStatuses(t, s)
	pending := 0
	for _, r := range rows {
		if strings.HasSuffix(r, ":pending") {
			pending++
		}
	}
	if len(rows) != 4 || pending != 1 || rows[3] != "c4:pending" {
		t.Fatalf("rows = %v", rows)
	}
}

func TestAnApprovedDecisionIsNeverSupersededAutomatically(t *testing.T) {
	s, ctx := shadow(t)
	first := kickRequest(t, ctx, s, "c1")
	decide(t, ctx, s, first.Approval.ID, "pending", "approved")
	second := kickRequest(t, ctx, s, "c2")
	if second.Superseded != nil {
		t.Fatalf("an approval is not superseded without --supersedes: %v", *second.Superseded)
	}
	if got := approvalStatuses(t, s); !reflect.DeepEqual(got, []string{"c1:approved", "c2:pending"}) {
		t.Fatalf("statuses = %v", got)
	}
	third, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "agm-kick", Purpose: "rebuild", Scope: "release rebuild", TargetCommit: strPtr("c3"), Supersedes: &first.Approval.ID}, false)
	if err != nil || third.Superseded == nil || *third.Superseded != first.Approval.ID {
		t.Fatalf("explicit supersede = %+v, %v", third, err)
	}
}

func TestTheAutomaticSupersedeOnlyTouchesMyOwnRequests(t *testing.T) {
	s, ctx := shadow(t)
	var others []string
	for _, r := range [][2]string{{"someone-else", "rebuild"}, {"agm-kick", "restart"}} {
		out, err := CreateApproval(ctx, s, ApprovalRequest{Requester: r[0], Purpose: r[1], Scope: "s", TargetCommit: strPtr("c1"), RequesterUnverified: true}, true)
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, out.Approval.ID)
	}
	if mine := kickRequest(t, ctx, s, "c1"); mine.Superseded != nil {
		t.Fatalf("nothing of mine to supersede: %v", *mine.Superseded)
	}
	for _, id := range others {
		if a, err := ApprovalByID(ctx, s, id); err != nil || a.Status != "pending" {
			t.Fatalf("%s = %+v, %v", id, a, err)
		}
	}
}

func TestAnAutomaticTargetThatSlippedAwayDoesNotFailTheRequest(t *testing.T) {
	s, ctx := shadow(t)
	first := kickRequest(t, ctx, s, "c1")
	execStore(t, s, `UPDATE supervisor_approvals SET status='cancelled' WHERE id=?`, first.Approval.ID)
	second := kickRequest(t, ctx, s, "c2")
	if !second.Created || second.Superseded != nil {
		t.Fatalf("second = %+v", second)
	}
}

func TestTheSameEventKeyOnlyLandsOnce(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	_, first, err := supervisorinbox.PushInbox(ctx, s, "turn:t1:completed", "assignment_completed", nil, nil, nil, map[string]any{})
	if err != nil || !first {
		t.Fatalf("first = %v, %v", first, err)
	}
	_, again, err := supervisorinbox.PushInbox(ctx, s, "turn:t1:completed", "assignment_completed", nil, nil, nil, map[string]any{})
	if err != nil || again {
		t.Fatalf("a duplicate event is dropped: %v, %v", again, err)
	}
	if p, err := PendingInbox(ctx, s); err != nil || len(p) != 1 {
		t.Fatalf("pending = %d, %v", len(p), err)
	}
}

func TestDeliveryDoesNotCloseAnEventButAnAckDoes(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	id := push(t, ctx, s, "k1", "assignment_completed")
	if err := MarkDeliveredInbox(ctx, s, []string{id}, "turn-9", "ok"); err != nil {
		t.Fatal(err)
	}
	if p, err := PendingInbox(ctx, s); err != nil || len(p) != 0 {
		t.Fatalf("delivered events are not offered again: %d, %v", len(p), err)
	}
	pending := func() (int64, error) { return PendingCount(ctx, s) }
	if n := count(t, pending); n != 1 {
		t.Fatalf("but they are still outstanding: %d", n)
	}
	if ok, err := AckInbox(ctx, s, id); err != nil || !ok {
		t.Fatalf("ack = %v, %v", ok, err)
	}
	if n := count(t, pending); n != 0 {
		t.Fatalf("pending after ack = %d", n)
	}
	if ok, err := AckInbox(ctx, s, "nope"); err != nil || ok {
		t.Fatalf("ack unknown = %v, %v", ok, err)
	}
}

func TestTheOpenInboxIsOldestFirstAndDrainsWithAcks(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	for i := range 5 {
		id := push(t, ctx, s, fmt.Sprintf("k%d", i), "health_changed")
		execStore(t, s, `UPDATE supervisor_inbox SET created_at=? WHERE id=?`, fmt.Sprintf("2026-09-11T00:00:0%dZ", i), id)
	}
	keys := func(limit int64) ([]string, []InboxRow) {
		rows, err := OpenInbox(ctx, s, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.EventKey)
		}
		return out, rows
	}
	got, open := keys(10)
	if !reflect.DeepEqual(got, []string{"k0", "k1", "k2", "k3", "k4"}) {
		t.Fatalf("open = %v", got)
	}
	if two, _ := keys(2); len(two) != 2 {
		t.Fatalf("--limit applies: %v", two)
	}
	if ok, err := AckInbox(ctx, s, open[0].ID); err != nil || !ok {
		t.Fatalf("ack = %v, %v", ok, err)
	}
	if err := MarkDeliveredInbox(ctx, s, []string{open[1].ID}, "t1", "ok"); err != nil {
		t.Fatal(err)
	}
	if got, _ := keys(10); !reflect.DeepEqual(got, []string{"k1", "k2", "k3", "k4"}) {
		t.Fatalf("delivered is still open; handled is gone: %v", got)
	}
	if n := count(t, func() (int64, error) { return OpenInboxCount(ctx, s) }); n != 4 {
		t.Fatalf("open inbox count = %d", n)
	}
	if n := count(t, func() (int64, error) { return OpenAssignmentCount(ctx, s) }); n != 0 {
		t.Fatalf("open assignments = %d", n)
	}
	if n := count(t, func() (int64, error) { return PendingCount(ctx, s) }); n != 4 {
		t.Fatalf("pending = %d", n)
	}
}

func TestAnAssignmentRemembersTheFilesItWasHanded(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	owns := []string{"daemon/src/supervisor", "scripts/agm.py"}
	a, err := InsertAssignmentLinked(ctx, s, NewAssignment{TargetBotID: "bot1", ClientRequest: "req-o", Text: "x", Ownership: owns, ExpectsReview: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Ownership(), owns) || a.ToJSON()["ownership"].([]string)[1] != "scripts/agm.py" {
		t.Fatalf("ownership = %v / %v", a.Ownership(), a.ToJSON()["ownership"])
	}
	b, err := InsertAssignmentLinked(ctx, s, NewAssignment{TargetBotID: "bot2", ClientRequest: "req-p", Text: "x", ExpectsReview: true})
	if err != nil || len(b.Ownership()) != 0 {
		t.Fatalf("b = %v, %v", b.Ownership(), err)
	}
}

func TestTwoExecutorsRaceForOneWindowAndOnlyOneGetsIt(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	soon := "2099-01-01T00:00:00Z"
	acquire := func(owner, approval string) *Lease {
		l, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "rebuild", Owner: owner, ApprovalID: strPtr(approval), TargetCommit: strPtr("abc"), ExpiresAt: soon})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := acquire("bot-a", "ap1")
	if first == nil {
		t.Fatal("first acquire wins")
	}
	if second := acquire("bot-b", "ap2"); second != nil {
		t.Fatalf("the second executor is refused while the window is held: %+v", second)
	}
	if first.Owner == nil || *first.Owner != "bot-a" || !first.HeldAt(db.Now()) {
		t.Fatalf("first = %+v", first)
	}
	renew := func(owner string, fence int64) bool {
		ok, err := RenewLease(ctx, s, "rebuild", owner, fence, soon)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !renew("bot-a", first.Fence) || renew("bot-b", first.Fence) || renew("bot-a", first.Fence-1) {
		t.Fatal("only the holder with the current fence renews")
	}
	release := func() bool {
		ok, err := ReleaseLease(ctx, s, "rebuild", "bot-a", first.Fence)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !release() || release() {
		t.Fatal("release once, then a no-op")
	}
	second := acquire("bot-b", "ap2")
	if second == nil || second.Fence <= first.Fence {
		t.Fatalf("free again and the fence only goes up: %+v", second)
	}
}

func TestAnExpiredLeaseIsTakenOverAndTheOldTokenStopsWorking(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	dead, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "restart", Owner: "bot-a", ExpiresAt: "2000-01-01T00:00:00Z"})
	if err != nil || dead == nil || dead.HeldAt(db.Now()) {
		t.Fatalf("dead = %+v, %v", dead, err)
	}
	next, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "restart", Owner: "bot-b", ExpiresAt: "2099-01-01T00:00:00Z"})
	if err != nil || next == nil || next.Owner == nil || *next.Owner != "bot-b" {
		t.Fatalf("an expired lease does not block the next window: %+v, %v", next, err)
	}
	if ok, err := RenewLease(ctx, s, "restart", "bot-a", dead.Fence, "2099-01-01T00:00:00Z"); err != nil || ok {
		t.Fatalf("old holder renew = %v, %v", ok, err)
	}
	if ok, err := ReleaseLease(ctx, s, "restart", "bot-a", dead.Fence); err != nil || ok {
		t.Fatalf("old holder release = %v, %v", ok, err)
	}
}

func TestOneRequestIDIsOneApproval(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	ask := func(rid *string) ApprovalOutcome {
		out, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "k8bw2f", Purpose: "restart", Scope: "daemon", TargetCommit: strPtr("ca7b22d"), RequestID: rid, RequesterUnverified: true}, false)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := ask(strPtr("restart-ca7b22d"))
	if !first.Created || first.Approval.ClientRequestID == nil || *first.Approval.ClientRequestID != "restart-ca7b22d" {
		t.Fatalf("first = %+v", first)
	}
	again := ask(strPtr("restart-ca7b22d"))
	if again.Created || again.Approval.ID != first.Approval.ID || approvalCount(t, ctx, s) != 1 {
		t.Fatalf("a resend is not a new row: %+v", again)
	}
	other := ask(strPtr("restart-ca7b22d-retry"))
	if !other.Created || other.Approval.ID == first.Approval.ID || approvalCount(t, ctx, s) != 2 {
		t.Fatalf("other = %+v", other)
	}
	a, b := ask(nil), ask(nil)
	if !a.Created || !b.Created || a.Approval.ID == b.Approval.ID || approvalCount(t, ctx, s) != 4 {
		t.Fatalf("no request id = %+v / %+v", a, b)
	}
}

func TestTheSameRequestIDWithDifferentContentIsRefused(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	req := func(purpose, scope, commit string) ApprovalRequest {
		return ApprovalRequest{Requester: "bot", Purpose: purpose, Scope: scope, TargetCommit: strPtr(commit), RequestID: strPtr("nightly"), RequesterUnverified: true}
	}
	first, err := CreateApproval(ctx, s, req("rebuild", "daemon", "abc123"), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ purpose, scope, commit, field string }{
		{"rebuild", "daemon", "def456", "target_commit"},
		{"restart", "daemon", "abc123", "purpose"},
		{"rebuild", "web", "abc123", "scope"},
	} {
		_, err := CreateApproval(ctx, s, req(c.purpose, c.scope, c.commit), false)
		var m *ApprovalRequestMismatch
		if !errors.As(err, &m) || m.Field != c.field || m.ApprovalID != first.Approval.ID {
			t.Fatalf("%s: err = %v", c.field, err)
		}
	}
	kept, err := ApprovalByID(ctx, s, first.Approval.ID)
	if err != nil || kept.Purpose != "rebuild" || kept.Scope != "daemon" || *kept.TargetCommit != "abc123" || approvalCount(t, ctx, s) != 1 {
		t.Fatalf("kept = %+v, %v", kept, err)
	}
}

func TestADecidedRequestIDComesBackAsItself(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	for _, status := range []string{"approved", "denied", "revoked", "consumed"} {
		req := ApprovalRequest{Requester: "bot", Purpose: "rebuild", Scope: "daemon", TargetCommit: strPtr("abc123"), RequestID: strPtr("win-" + status), RequesterUnverified: true}
		first, err := CreateApproval(ctx, s, req, false)
		if err != nil {
			t.Fatal(err)
		}
		decide(t, ctx, s, first.Approval.ID, "pending", status)
		again, err := CreateApproval(ctx, s, req, false)
		if err != nil || again.Created || again.Approval.ID != first.Approval.ID || again.Approval.Status != status {
			t.Fatalf("%s: again = %+v, %v", status, again, err)
		}
	}
	if n := approvalCount(t, ctx, s); n != 4 {
		t.Fatalf("approvals = %d", n)
	}
}

func TestEveryOpenStateShowsUpWhereOwnershipIsChecked(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	for i, st := range supervisorinbox.OpenStates {
		a, err := InsertAssignmentLinked(ctx, s, NewAssignment{TargetBotID: "b", ClientRequest: fmt.Sprintf("crid-%d", i), Text: "做事", Ownership: []string{"daemon/src"}, ExpectsReview: true})
		if err != nil {
			t.Fatal(err)
		}
		execStore(t, s, `UPDATE supervisor_assignments SET status=? WHERE id=?`, st, a.ID)
	}
	if n := count(t, func() (int64, error) { return OpenAssignmentCount(ctx, s) }); n != int64(len(supervisorinbox.OpenStates)) {
		t.Fatalf("open count = %d", n)
	}
	var unsettled []Assignment
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		unsettled, err = supervisorinbox.UnsettledAssignments(ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, st := range supervisorinbox.OpenStates {
		if !slices.ContainsFunc(unsettled, func(a Assignment) bool { return a.Status == st }) {
			t.Errorf("%s missing from the ownership check list", st)
		}
	}
	if slices.Contains(supervisorinbox.StalledStates, "quota_blocked") || slices.Contains(supervisorinbox.StalledStates, "blocked") {
		t.Error("blocked states are not stalled states")
	}
}

func TestTakingOverAnExpiredLeaseConsumesTheApprovalItRestedOn(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	approved := func() string {
		a, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "restart", Scope: "daemon", RequesterUnverified: true}, false)
		if err != nil {
			t.Fatal(err)
		}
		decide(t, ctx, s, a.Approval.ID, "pending", "approved")
		return a.Approval.ID
	}
	acquire := func(owner, approval, expires string) {
		if l, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "restart", Owner: owner, ApprovalID: &approval, ExpiresAt: expires, Detail: map[string]any{}}); err != nil || l == nil {
			t.Fatalf("acquire %s = %+v, %v", owner, l, err)
		}
	}
	status := func(id string) string {
		a, err := ApprovalByID(ctx, s, id)
		if err != nil || a == nil {
			t.Fatalf("approval %s = %v, %v", id, a, err)
		}
		return a.Status
	}
	first := approved()
	acquire("runner-1", first, time.Now().UTC().Add(-5*time.Minute).Format(time.RFC3339))
	if st := status(first); st != "approved" {
		t.Fatalf("first before takeover = %s", st)
	}
	second := approved()
	acquire("runner-2", second, time.Now().UTC().Add(5*time.Minute).Format(time.RFC3339))
	if status(first) != "consumed" || status(second) != "approved" {
		t.Fatalf("first = %s, second = %s", status(first), status(second))
	}
	notes, err := ApprovalDecisions(ctx, s)
	if err != nil || len(notes[first]) == 0 {
		t.Fatalf("the consumption is on the decision record: %v, %v", notes[first], err)
	}
}

func TestAnApprovalIsDecidedOnceAndRevocable(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	out, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "rebuild", Scope: "daemon/", TargetCommit: strPtr("abc123"), ExpiresAt: strPtr("2099-01-01T00:00:00Z"), RequesterUnverified: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	a := out.Approval
	at, commit := "2026-09-12T12:00:00Z", strPtr("abc123")
	if a.Status != "pending" || a.Refusal(at, "rebuild", commit) != "approval_not_decided" {
		t.Fatalf("pending = %+v / %q", a, a.Refusal(at, "rebuild", commit))
	}
	a = decide(t, ctx, s, a.ID, "pending", "approved")
	if a.Refusal(at, "rebuild", commit) != "" || a.DecidedBy == nil || *a.DecidedBy != "AGM" {
		t.Fatalf("approved = %+v", a)
	}
	a = decide(t, ctx, s, a.ID, "approved", "revoked")
	if a.Refusal(at, "rebuild", commit) != "approval_revoked" || approvalCount(t, ctx, s) != 1 {
		t.Fatalf("revoked = %+v", a)
	}
}

func TestOldLargeHandledInboxPayloadsAreCompactedButNothingElseIsTouched(t *testing.T) {
	s, ctx := shadow(t)
	items := make([]string, 400)
	for i := range items {
		items[i] = strings.Repeat("x", 100)
	}
	big := map[string]any{"supervisor": map[string]any{"assignments": items}}
	small := map[string]any{"note": "small"}
	dayAgo := db.IsoIn(-26 * 3600)
	ids := map[string]string{}
	for _, c := range []struct {
		name    string
		payload map[string]any
		state   string
		updated string
	}{
		{"old_big_handled", big, "handled", dayAgo},
		{"new_big_handled", big, "handled", db.Now()},
		{"old_small_handled", small, "handled", dayAgo},
		{"old_big_pending", big, "pending", dayAgo},
		{"old_big_delivered", big, "delivered", dayAgo},
	} {
		id, _, err := supervisorinbox.PushInbox(ctx, s, "k:"+c.name, "health_changed", nil, nil, nil, c.payload)
		if err != nil {
			t.Fatal(err)
		}
		execStore(t, s, `UPDATE supervisor_inbox SET state=?, updated_at=? WHERE id=?`, c.state, c.updated, id)
		ids[c.name] = id
	}
	rowsNow := func() int { return len(queryStrings(t, s, `SELECT id FROM supervisor_inbox`)) }
	before := rowsNow()
	if n, err := CompactHandledPayloads(ctx, s, 24*3600, 16*1024); err != nil || n != 1 {
		t.Fatalf("compact = %d, %v", n, err)
	}
	if after := rowsNow(); after != before {
		t.Fatalf("rows %d → %d", before, after)
	}
	payload := func(name string) map[string]any {
		var v map[string]any
		if err := json.Unmarshal([]byte(queryStrings(t, s, `SELECT payload_json FROM supervisor_inbox WHERE id=?`, ids[name])[0]), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	compacted := payload("old_big_handled")
	if compacted["compacted"] != true || compacted["original_bytes"].(float64) <= 16*1024 {
		t.Fatalf("compacted = %v", compacted)
	}
	if k := queryStrings(t, s, `SELECT event_key FROM supervisor_inbox WHERE id=?`, ids["old_big_handled"]); k[0] != "k:old_big_handled" {
		t.Fatalf("event key = %v", k)
	}
	roundTrip := func(v map[string]any) map[string]any {
		b, _ := json.Marshal(v)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}
	for _, untouched := range []string{"new_big_handled", "old_big_pending", "old_big_delivered"} {
		if !reflect.DeepEqual(payload(untouched), roundTrip(big)) {
			t.Fatalf("%s was touched", untouched)
		}
	}
	if !reflect.DeepEqual(payload("old_small_handled"), roundTrip(small)) {
		t.Fatal("the small payload was touched")
	}
	if n, err := CompactHandledPayloads(ctx, s, 24*3600, 16*1024); err != nil || n != 0 {
		t.Fatalf("second compact = %d, %v", n, err)
	}
}

func TestADecidedAssignmentGetsNoStaleQuotaBlockedNotification(t *testing.T) {
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	a, err := InsertAssignmentLinked(ctx, s, NewAssignment{TargetBotID: "bot1", ClientRequest: "req-park-race", Text: "做 A", ExpectsReview: true})
	if err != nil {
		t.Fatal(err)
	}
	if moved, err := MarkDelivered(ctx, s, a.ID, "turn-park-race", "ok"); err != nil || !moved {
		t.Fatalf("deliver = %v, %v", moved, err)
	}
	if d, err := ReviewWithFollowup(ctx, s, a.ID, "delivered", "cancel", "AGM", "cli", strPtr("改主意"), nil, nil); err != nil || d == nil {
		t.Fatalf("cancel lands first: %+v, %v", d, err)
	}
	parked, err := ParkQuotaBlocked(ctx, s, a.ID, "2026-09-13T01:00:00Z", "撞到上限", "qb:park-race", map[string]any{})
	if err != nil || parked.Moved || parked.EventNew {
		t.Fatalf("the guard holds and no event is born: %+v, %v", parked, err)
	}
	if st := queryStrings(t, s, `SELECT status FROM supervisor_assignments WHERE id=?`, a.ID); st[0] != "cancelled" {
		t.Fatalf("status = %v", st)
	}
	pending, err := PendingInbox(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range pending {
		if e.Kind == "assignment_quota_blocked" {
			t.Fatalf("a cancelled assignment must not tell AGM it is waiting for quota: %+v", e)
		}
	}
}
