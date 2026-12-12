package health

import (
	"context"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func TestPatrolFoldsRepeatedHealthAndFlappingIncidentsBeforeWaking(t *testing.T) {
	t.Parallel()
	s := healthShadowStore(t)
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	push := func(key, kind string, payload map[string]any) {
		t.Helper()
		if _, _, err := supervisorinbox.PushInbox(ctx, s, key, kind, nil, nil, nil, payload); err != nil {
			t.Fatal(err)
		}
	}
	for i, st := range []string{"degraded", "healthy", "degraded"} {
		key := fmt.Sprintf("health:%d", i)
		push(key, "health_changed", map[string]any{"manager_health": map[string]any{"status": st}})
		if err := s.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "UPDATE supervisor_inbox SET created_at=? WHERE event_key=?", fmt.Sprintf("2026-09-13T00:00:0%dZ", i), key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	push("incident:I1:opened", "incident_opened", map[string]any{})
	push("incident:I1:resolved", "incident_resolved", map[string]any{})
	push("incident:I2:opened", "incident_opened", map[string]any{})
	if _, err := Classify(ctx, s); err != nil {
		t.Fatal(err)
	}

	if n, err := store.CoalescePatrol(ctx, s); err != nil || n != 4 {
		t.Fatalf("two older health rows plus one flap pair: merged = %d, %v", n, err)
	}
	due, err := store.PatrolDueFor(ctx, s, store.RolePatrol, true, "2999-01-01T00:00:00Z", 5)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range due {
		keys = append(keys, e.EventKey)
	}
	if len(keys) != 2 || keys[0] != "health:2" || keys[1] != "incident:I2:opened" {
		t.Fatalf("due = %v", keys)
	}
	r, err := store.GetRole(ctx, s, store.RolePatrol)
	if err != nil || r.Merged != 4 {
		t.Fatalf("patrol merged = %+v, %v", r, err)
	}
	if n, err := store.CoalescePatrol(ctx, s); err != nil || n != 0 {
		t.Fatalf("a second pass merges nothing: %d, %v", n, err)
	}
}
