package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestPendingInboxEventsNobodyTouchedForADayAreClosedNotDeleted(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	stale, fresh := db.IsoIn(-25*3600), db.IsoIn(-23*3600)
	ids := map[string]string{}
	for _, c := range []struct{ name, kind, state, updated string }{
		{"stale_request", "bot_request", "pending", stale},
		{"stale_deploy", "deploy_waiting", "pending", stale},
		{"stale_ops", "ops_alert", "pending", stale},
		{"fresh_request", "bot_request", "pending", fresh},
		{"stale_approval", "approval_requested", "pending", stale},
		{"stale_delivered", "ops_alert", "delivered", stale},
		{"stale_gave_up", "bot_request", "gave_up", stale},
	} {
		id := push(t, ctx, s, "k:"+c.name, c.kind)
		execT(t, ctx, s, `UPDATE supervisor_inbox SET state=?, updated_at=? WHERE id=?`, c.state, c.updated, id)
		ids[c.name] = id
	}
	if n, err := ExpireStalePending(ctx, s, ExpirePendingAfterSecs); err != nil || n != 3 {
		t.Fatalf("expire = %d, %v; want the three stale pending non-approval rows", n, err)
	}
	want := map[string]string{
		"stale_request": "handled/daemon", "stale_deploy": "handled/daemon", "stale_ops": "handled/daemon",
		"fresh_request": "pending/", "stale_approval": "pending/", "stale_delivered": "delivered/", "stale_gave_up": "gave_up/",
	}
	for name, id := range ids {
		var got string
		if err := s.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, `SELECT state || '/' || COALESCE(acked_by,'') FROM supervisor_inbox WHERE id=?`, id)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				return rows.Scan(&got)
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want[name] {
			t.Errorf("%s = %s, want %s", name, got, want[name])
		}
	}
	if n, _ := ExpireStalePending(ctx, s, ExpirePendingAfterSecs); n != 0 {
		t.Fatalf("second pass must be a no-op: %d", n)
	}
}
