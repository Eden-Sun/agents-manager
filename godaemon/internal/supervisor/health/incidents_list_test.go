package health

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestAnIncidentIsOneRowPerResourceAndARecurrenceIsANewOne(t *testing.T) {
	s := healthShadowStore(t)
	ctx := context.Background()
	first, opened, err := OpenIncident(ctx, s, "host_disconnected", "mac2", "degraded", map[string]any{"host": "mac2"}, false)
	if err != nil || !opened {
		t.Fatalf("open = %v, %v", opened, err)
	}
	again, opened, err := OpenIncident(ctx, s, "host_disconnected", "mac2", "degraded", map[string]any{}, false)
	if err != nil || opened {
		t.Fatalf("a second tick refreshes the incident, it does not open another: %v, %v", opened, err)
	}
	if again.ID != first.ID || again.Occurrences != 2 {
		t.Fatalf("again = %+v", again)
	}
	if open, err := OpenIncidents(ctx, s); err != nil || len(open) != 1 {
		t.Fatalf("open incidents = %d, %v", len(open), err)
	}
	resolved, err := ResolveIncident(ctx, s, "host_disconnected", "mac2", false)
	if err != nil || resolved == nil || resolved.Status != "resolved" || resolved.ResolvedAt == nil {
		t.Fatalf("resolved = %+v, %v", resolved, err)
	}
	if open, err := OpenIncidents(ctx, s); err != nil || len(open) != 0 {
		t.Fatalf("open after resolve = %d, %v", len(open), err)
	}
	if twice, err := ResolveIncident(ctx, s, "host_disconnected", "mac2", false); err != nil || twice != nil {
		t.Fatalf("resolving twice is a no-op: %+v, %v", twice, err)
	}
	third, opened, err := OpenIncident(ctx, s, "host_disconnected", "mac2", "degraded", map[string]any{}, false)
	if err != nil || !opened || third.ID == first.ID {
		t.Fatalf("the same fault coming back is a new occurrence: %+v, %v, %v", third, opened, err)
	}
	all, err := Incidents(ctx, s, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("the resolved one is still on the record: %d, %v", len(all), err)
	}
	if all[0].ID != third.ID {
		t.Fatalf("newest first: %+v", all)
	}
	if one, err := Incidents(ctx, s, 1); err != nil || len(one) != 1 {
		t.Fatalf("limit = %d, %v", len(one), err)
	}
}

func TestWorkThatKeepsRetryingIsVisibleEvenThoughItNeverLooksIdle(t *testing.T) {
	s := healthShadowStore(t)
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	a, err := store.InsertAssignmentLinked(ctx, s, store.NewAssignment{TargetBotID: "stopped-bot", ClientRequest: "req-r", Text: "做事", ExpectsReview: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE supervisor_assignments SET created_at='2020-01-01T00:00:00.000Z' WHERE id=?`, a.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if err := store.Defer(ctx, s, a.ID, "2099-01-01T00:00:00Z", "bot has no active run"); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := time.Now().UTC().Add(-60 * time.Second).Format("2006-01-02T15:04:05.000Z")
	var idle, undelivered []probeAssignment
	read := func() {
		t.Helper()
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			if idle, err = assignmentsIdleSince(ctx, q, cutoff); err != nil {
				return err
			}
			undelivered, err = assignmentsUndeliveredSince(ctx, q, cutoff)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if len(idle) != 0 {
		t.Fatalf("the idle probe is blind to it: %+v", idle)
	}
	if len(undelivered) != 1 || undelivered[0].Attempts != 20 || undelivered[0].Error == nil || *undelivered[0].Error != "bot has no active run" ||
		undelivered[0].NextAttemptAt == nil || *undelivered[0].NextAttemptAt != "2099-01-01T00:00:00Z" {
		t.Fatalf("never-delivered work is clocked from created_at: %+v", undelivered)
	}
	if moved, err := store.MarkDelivered(ctx, s, a.ID, "t1", "ok"); err != nil || !moved {
		t.Fatalf("deliver = %v, %v", moved, err)
	}
	read()
	if len(undelivered) != 0 {
		t.Fatalf("delivered work leaves the probe: %+v", undelivered)
	}
}
