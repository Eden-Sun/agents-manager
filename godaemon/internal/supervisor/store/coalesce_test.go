package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func inboxRow(t *testing.T, ctx context.Context, s *db.CoreStore, id, key, kind, at string) {
	t.Helper()
	execT(t, ctx, s, `INSERT INTO supervisor_inbox (id, supervisor_id, event_key, kind, state, role, created_at, updated_at)
                 VALUES (?,?,?,?,'pending','patrol',?,?)`, id, SupervisorID, key, kind, at, at)
}

func one(t *testing.T, s *db.CoreStore, stmt string, args ...any) string {
	t.Helper()
	got := queryStrings(t, s, stmt, args...)
	if len(got) != 1 {
		t.Fatalf("%s: %v", stmt, got)
	}
	return got[0]
}

func patrolMerged(t *testing.T, ctx context.Context, s *db.CoreStore) int64 {
	t.Helper()
	r, err := GetRole(ctx, s, RolePatrol)
	if err != nil {
		t.Fatal(err)
	}
	return r.Merged
}

func TestCoalescePatrolKeepsTheRowWrittenLastEvenIfItsULIDSortsFirst(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	at := "2026-09-18T00:00:00.000Z"
	inboxRow(t, ctx, s, "01ZZZZZZZZZZZZZZZZZZZZZZZZ", "health:old", "health_changed", at)
	inboxRow(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAAA", "health:new", "health_changed", at)

	n, err := CoalescePatrol(ctx, s)
	if err != nil || n != 1 {
		t.Fatalf("merged = %d, %v", n, err)
	}
	if kept := one(t, s, "SELECT event_key FROM supervisor_inbox WHERE state='pending'"); kept != "health:new" {
		t.Fatalf("kept %s", kept)
	}
	if st := one(t, s, "SELECT state || '|' || IFNULL(merged_into,'') || '|' || IFNULL(acked_by,'') FROM supervisor_inbox WHERE event_key='health:old'"); st != "handled|01AAAAAAAAAAAAAAAAAAAAAAAA|daemon" {
		t.Fatalf("merged row = %s", st)
	}
	if m := patrolMerged(t, ctx, s); m != 1 {
		t.Fatalf("patrol merged = %d", m)
	}
}

func TestCoalescePatrolPreservesAHealthChangeThatWasAlreadyDelivered(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	inboxRow(t, ctx, s, "health-delivered", "health:delivered", "health_changed", "2026-09-18T00:00:00.000Z")
	inboxRow(t, ctx, s, "health-middle", "health:middle", "health_changed", "2026-09-18T00:00:01.000Z")
	inboxRow(t, ctx, s, "health-latest", "health:latest", "health_changed", "2026-09-18T00:00:02.000Z")
	execT(t, ctx, s, `UPDATE supervisor_inbox SET notify_turn_id='turn-1', delivered_at='2026-09-18T00:00:00.500Z', claimed_by='patrol'
              WHERE event_key='health:delivered'`)

	n, err := CoalescePatrol(ctx, s)
	if err != nil || n != 1 {
		t.Fatalf("merged = %d, %v", n, err)
	}
	if st := one(t, s, "SELECT state || '|' || IFNULL(merged_into,'') FROM supervisor_inbox WHERE event_key='health:delivered'"); st != "pending|" {
		t.Fatalf("delivered row = %s", st)
	}
	if st := one(t, s, "SELECT merged_into FROM supervisor_inbox WHERE event_key='health:middle'"); st != "health-latest" {
		t.Fatalf("middle merged into %s", st)
	}
}

func TestCoalescePatrolClosesAnIncidentThatOpenedAndResolvedBeforeDelivery(t *testing.T) {
	t.Parallel()
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	at := "2026-09-18T00:00:00.000Z"
	inboxRow(t, ctx, s, "inc-open", "incident:host:x:opened", "incident_opened", at)
	inboxRow(t, ctx, s, "inc-res", "incident:host:x:resolved", "incident_resolved", at)
	inboxRow(t, ctx, s, "inc2-open", "incident:host:y:opened", "incident_opened", at)
	inboxRow(t, ctx, s, "inc2-res", "incident:host:y:resolved", "incident_resolved", at)
	execT(t, ctx, s, "UPDATE supervisor_inbox SET notify_turn_id='turn-9', delivered_at=? WHERE id='inc2-open'", at)

	n, err := CoalescePatrol(ctx, s)
	if err != nil || n != 2 {
		t.Fatalf("merged = %d, %v", n, err)
	}
	for _, id := range []string{"inc-open", "inc-res"} {
		if st := one(t, s, "SELECT state || '|' || IFNULL(merged_into,'') FROM supervisor_inbox WHERE id=?", id); st != "handled|inc-res" {
			t.Fatalf("%s = %s", id, st)
		}
	}
	if got := queryStrings(t, s, "SELECT id FROM supervisor_inbox WHERE state='pending' ORDER BY id"); len(got) != 2 || got[0] != "inc2-open" || got[1] != "inc2-res" {
		t.Fatalf("a delivered open keeps its resolve visible: %v", got)
	}
	if m := patrolMerged(t, ctx, s); m != 2 {
		t.Fatalf("patrol merged = %d", m)
	}
	if n, err := CoalescePatrol(ctx, s); err != nil || n != 0 {
		t.Fatalf("second pass merged = %d, %v", n, err)
	}
}
