package store

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func push(t *testing.T, ctx context.Context, s *db.CoreStore, key, kind string) string {
	t.Helper()
	id, inserted, err := supervisorinbox.PushInbox(ctx, s, key, kind, nil, nil, nil, map[string]any{})
	if err != nil || !inserted {
		t.Fatalf("push %s = %v, %v", key, inserted, err)
	}
	return id
}

func execT(t *testing.T, ctx context.Context, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, f func() (int64, error)) int64 {
	t.Helper()
	n, err := f()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPendingCountsOpenWorkAsWellAsUnhandledNews(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	pending := func() (int64, error) { return PendingCount(ctx, s) }
	rowWith(t, s, "pc1", "queued", 1)
	if n := count(t, pending); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	if moved, err := MarkDelivered(ctx, s, "pc1", "t1", "ok"); err != nil || !moved {
		t.Fatalf("deliver = %v, %v", moved, err)
	}
	if n := count(t, pending); n != 1 {
		t.Fatalf("delivered work is still open work: %d", n)
	}
	done := "done"
	if _, err := SettleAndNotify(ctx, s, "pc1", "completed", true, &done, nil, "k-done", "assignment_completed", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pending); n != 2 {
		t.Fatalf("a finished turn is still open work, plus the notification nobody has read: %d", n)
	}
	if n := count(t, func() (int64, error) { return AwaitingReviewCount(ctx, s) }); n != 1 {
		t.Fatalf("awaiting review = %d", n)
	}
	reason, evidence := "編譯通過", "turn t1"
	if _, err := Review(ctx, s, "pc1", "accept", "AGM", "cli", &reason, &evidence, nil); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "pc1"); *st.Status != "completed" || st.Result == nil || *st.Result != "done" {
		t.Fatalf("accepted row = %+v", st)
	}
	if n := count(t, func() (int64, error) { return OpenAssignmentCount(ctx, s) }); n != 0 {
		t.Fatalf("accepted work leaves the open list: %d", n)
	}
	if n := count(t, func() (int64, error) { return AwaitingReviewCount(ctx, s) }); n != 0 {
		t.Fatalf("awaiting review after accept = %d", n)
	}
}

func TestNotificationsAreRetriedABoundedNumberOfTimesAndNeverDropped(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	id := push(t, ctx, s, "k1", "assignment_completed")
	ids := []string{id}
	due := func(now string) []InboxRow {
		t.Helper()
		rows, err := DueInbox(ctx, s, now, 5)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	if err := DeferNotify(ctx, s, ids, "2099-01-01T00:00:00Z", "delivery failed"); err != nil {
		t.Fatal(err)
	}
	if len(due("2026-09-12T00:00:00Z")) != 0 {
		t.Fatal("backoff holds it")
	}
	if len(due("2099-06-01T00:00:00Z")) != 1 {
		t.Fatal("and then releases it")
	}

	if err := MarkDeliveredInbox(ctx, s, ids, "turn-7", "unknown"); err != nil {
		t.Fatal(err)
	}
	if p, err := PendingInbox(ctx, s); err != nil || len(p) != 0 {
		t.Fatalf("pending = %v, %v", p, err)
	}
	if d, err := DeliveredInbox(ctx, s); err != nil || len(d) != 1 {
		t.Fatalf("delivered = %v, %v", d, err)
	}
	if ok, err := RequeueInbox(ctx, s, id, "delivered but never acknowledged"); err != nil || !ok {
		t.Fatalf("requeue = %v, %v", ok, err)
	}
	p, err := PendingInbox(ctx, s)
	if err != nil || len(p) != 1 {
		t.Fatalf("pending = %v, %v", p, err)
	}
	if p[0].NotifyTurnID == nil || *p[0].NotifyTurnID != "turn-7" {
		t.Fatalf("notify_turn_id = %v", p[0].NotifyTurnID)
	}
	if p[0].NotifyDelivery == nil || *p[0].NotifyDelivery != "unknown" {
		t.Fatalf("unknown delivery stays unknown: %v", p[0].NotifyDelivery)
	}
	if ok, _ := RequeueInbox(ctx, s, id, "again"); ok {
		t.Fatal("only a delivered event can be requeued")
	}

	for range 5 {
		if err := DeferNotify(ctx, s, ids, "2000-01-01T00:00:00Z", "nope"); err != nil {
			t.Fatal(err)
		}
	}
	if len(due("2099-01-01T00:00:00Z")) != 0 {
		t.Fatal("budget spent, no more sends")
	}
	ex, err := ExhaustedInbox(ctx, s, 5)
	if err != nil || ex.Total != 1 {
		t.Fatalf("and it is visible as an incident source: %+v, %v", ex, err)
	}
	if n := count(t, func() (int64, error) { return OpenInboxCount(ctx, s) }); n != 1 {
		t.Fatalf("still owed, never swallowed: %d", n)
	}
}

func TestAPatrolClaimedEventThatRoutesToTheResponderIsThePatrolsWhenItRunsOutOfRetries(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	claimed := push(t, ctx, s, "k-claimed", "approval_requested")
	responders := push(t, ctx, s, "k-responder", "approval_requested")
	unclassified := push(t, ctx, s, "k-none", "approval_requested")
	execT(t, ctx, s, "UPDATE supervisor_inbox SET role='responder', claimed_by='patrol', notify_attempts=5 WHERE id=?", claimed)
	execT(t, ctx, s, "UPDATE supervisor_inbox SET role='responder', notify_attempts=5 WHERE id=?", responders)
	execT(t, ctx, s, "UPDATE supervisor_inbox SET notify_attempts=5 WHERE id=?", unclassified)

	ex, err := ExhaustedInbox(ctx, s, 5)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ex.Events {
		got = append(got, e.ID)
	}
	sort.Strings(got)
	want := []string{claimed, unclassified}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("exhausted = %v, want %v", got, want)
	}

	und, err := ResponderUndelivered(ctx, s, 5)
	if err != nil || len(und) != 1 || und[0].ID != responders {
		t.Fatalf("responder undelivered = %v, %v", und, err)
	}
}

func TestTheExhaustedProbeSamplesABoundedBatchButCountsThemAll(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	n := ExhaustedScanLimit + 7
	for i := range n {
		id := push(t, ctx, s, fmt.Sprintf("k%d", i), "health_changed")
		execT(t, ctx, s, "UPDATE supervisor_inbox SET notify_attempts=5, created_at=? WHERE id=?", fmt.Sprintf("2026-09-24T00:00:%02d.000Z", i), id)
	}
	got, err := ExhaustedInbox(ctx, s, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != n {
		t.Fatalf("總數是真的: %d", got.Total)
	}
	if int64(len(got.Events)) != ExhaustedScanLimit {
		t.Fatalf("樣本有上限: %d", len(got.Events))
	}
	if got.Events[0].EventKey != "k0" {
		t.Fatalf("樣本最舊的在前: %s", got.Events[0].EventKey)
	}
}

func TestDeferConflictCountsBusyRoundsAndKeepsTheFirstConflictTime(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	rowWith(t, s, "dc1", "queued", 1)
	rowWith(t, s, "dc2", "delivered", 1)
	read := func(id string) (int64, int64, *string, *string) {
		t.Helper()
		var rounds, attempts int64
		var since, errMsg *string
		if err := s.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT busy_rounds, attempts, conflict_since, error FROM supervisor_assignments WHERE id=?", id)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				return fmt.Errorf("no row %s", id)
			}
			return rows.Scan(&rounds, &attempts, &since, &errMsg)
		}); err != nil {
			t.Fatal(err)
		}
		return rounds, attempts, since, errMsg
	}
	if err := DeferConflict(ctx, s, "dc1", "2099-01-01T00:00:00Z", "busy"); err != nil {
		t.Fatal(err)
	}
	rounds, attempts, since, errMsg := read("dc1")
	if rounds != 1 || attempts != 0 || since == nil || errMsg == nil || *errMsg != "busy" {
		t.Fatalf("first conflict: rounds=%d attempts=%d since=%v err=%v", rounds, attempts, since, errMsg)
	}
	first := *since
	execT(t, ctx, s, "UPDATE supervisor_assignments SET conflict_since='2026-01-01T00:00:00.000Z' WHERE id='dc1'")
	if err := DeferConflict(ctx, s, "dc1", "2099-01-01T00:00:00Z", "busy again"); err != nil {
		t.Fatal(err)
	}
	rounds, attempts, since, _ = read("dc1")
	if rounds != 2 || attempts != 0 || *since != "2026-01-01T00:00:00.000Z" {
		t.Fatalf("second conflict: rounds=%d attempts=%d since=%v (first %s)", rounds, attempts, *since, first)
	}
	if err := DeferConflict(ctx, s, "dc2", "2099-01-01T00:00:00Z", "busy"); err != nil {
		t.Fatal(err)
	}
	if rounds, _, since, _ := read("dc2"); rounds != 0 || since != nil {
		t.Fatalf("only a queued row is deferred: rounds=%d since=%v", rounds, since)
	}
}

func TestGiveUpMovesOnlyADeliveredEventAndNotifiesInTheSameTransaction(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	id := push(t, ctx, s, "g1", "assignment_completed")
	if ok, err := GiveUpInboxAndNotify(ctx, s, id, "too old", "gu:"+id, nil, nil, map[string]any{}); err != nil || ok {
		t.Fatalf("a pending event is not given up: %v, %v", ok, err)
	}
	if err := MarkDeliveredInbox(ctx, s, []string{id}, "turn-1", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := GiveUpInboxAndNotifyOn(ctx, inboxWriteFails{q}, id, "too old", "gu:"+id, nil, nil, map[string]any{})
		return err
	}); err == nil {
		t.Fatal("the notice write must fail")
	}
	if d, _ := DeliveredInbox(ctx, s); len(d) != 1 {
		t.Fatalf("a failed notice keeps the event delivered: %v", d)
	}
	if ok, err := GiveUpInboxAndNotify(ctx, s, id, "too old", "gu:"+id, nil, nil, map[string]any{}); err != nil || !ok {
		t.Fatalf("give up = %v, %v", ok, err)
	}
	if ok, _ := GiveUpInboxAndNotify(ctx, s, id, "too old", "gu:"+id, nil, nil, map[string]any{}); ok {
		t.Fatal("giving up twice moves nothing")
	}
	gaveUp, err := selectInt(ctx, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE id=? AND state='gave_up'", id)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := selectInt(ctx, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE kind='inbox_gave_up' AND event_key=?", "gu:"+id)
	if err != nil {
		t.Fatal(err)
	}
	if gaveUp != 1 || notices != 1 {
		t.Fatalf("gave_up=%d notices=%d", gaveUp, notices)
	}
}

func TestDeliveryCriticalAnywhereIsFalseOnAQuietStore(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	got, err := DeliveryCriticalAnywhere(ctx, s)
	if err != nil || got {
		t.Fatalf("quiet store = %v, %v", got, err)
	}
}

func TestTheInboxQueueSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"deferConflictSQL":             deferConflictSQL,
		"openAssignmentCountTemplate":  openAssignmentCountTemplate,
		"awaitingReviewCountSQL":       awaitingReviewCountSQL,
		"openInboxCountSQL":            openInboxCountSQL,
		"markDeliveredInboxSQL":        markDeliveredInboxSQL,
		"deferNotifySQL":               deferNotifySQL,
		"giveUpInboxSQL":               giveUpInboxSQL,
		"pendingInboxSQL":              pendingInboxSQL,
		"deliveredInboxSQL":            deliveredInboxSQL,
		"dueInboxTemplate":             dueInboxTemplate,
		"exhaustedOwnedTemplate":       exhaustedOwnedTemplate,
		"exhaustedCountTemplate":       exhaustedCountTemplate,
		"exhaustedSampleTemplate":      exhaustedSampleTemplate,
		"responderUndeliveredTemplate": responderUndeliveredTemplate,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}
