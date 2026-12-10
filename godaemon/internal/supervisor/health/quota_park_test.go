package health

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func TestAQuotaBlockParksAndThenResumesWithAFreshCRID(t *testing.T) {
	s := healthShadowStore(t)
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	a, err := store.InsertAssignmentLinked(ctx, s, store.NewAssignment{TargetBotID: "bot1", ClientRequest: "job-1", Text: "跑那個批次", ExpectsReview: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkDelivered(ctx, s, a.ID, "t1", "ok"); err != nil {
		t.Fatal(err)
	}
	row := func() store.Assignment {
		t.Helper()
		var out *store.Assignment
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			out, err = supervisorinbox.AssignmentByID(ctx, q, a.ID)
			return err
		}); err != nil || out == nil {
			t.Fatalf("row = %v, %v", out, err)
		}
		return *out
	}
	parked, err := store.ParkQuotaBlocked(ctx, s, a.ID, "2026-09-13T01:00:00Z", "撞到上限", "qb:1", map[string]any{})
	if err != nil || !parked.Moved || !parked.EventNew {
		t.Fatalf("park = %+v, %v", parked, err)
	}
	blocked := row()
	if blocked.Status != "quota_blocked" || blocked.ResumeAt == nil || *blocked.ResumeAt != "2026-09-13T01:00:00Z" || !blocked.IsOpen() {
		t.Fatalf("parked row = %+v", blocked)
	}
	var idle []probeAssignment
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		idle, err = assignmentsIdleSince(ctx, q, "2999-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(idle, func(p probeAssignment) bool { return p.ID == a.ID }) {
		t.Fatal("waiting for quota is not idle")
	}
	resumed, err := store.ResumeQuotaBlocked(ctx, s, a.ID, "qr:1", map[string]any{})
	if err != nil || !resumed.Moved {
		t.Fatalf("resume = %+v, %v", resumed, err)
	}
	back := row()
	if back.Status != "queued" || back.QuotaRetries != 1 || back.TurnID != nil {
		t.Fatalf("resumed row = %+v", back)
	}
	if back.DispatchCRID() != "job-1#r1" || a.DispatchCRID() != "job-1" {
		t.Fatalf("dispatch crid = %s / %s", back.DispatchCRID(), a.DispatchCRID())
	}
	pending, err := store.PendingInbox(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"assignment_quota_blocked", "assignment_quota_resumed"} {
		if !slices.ContainsFunc(pending, func(r store.InboxRow) bool { return r.Kind == kind }) {
			t.Fatalf("%s missing from %+v", kind, pending)
		}
	}
}
