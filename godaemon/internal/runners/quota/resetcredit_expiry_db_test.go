package quota

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func scanRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dests ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	return rows.Scan(dests...)
}

func TestEachCreditIsQueuedOnceInTheSupervisorInbox(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	clock := portstest.NewFakeClock(testNow.UnixMilli())
	quotas := map[string]qm.Quota{
		"mac_builder/codex:co0": codexQuota(rc("c1", "available", sp(at(20))), rc("c2", "available", sp(at(60)))),
	}
	alerts := InboxCreditAlerts{Store: store}
	if n := TickCreditExpiry(ctx, clock, alerts, quotas, nil, nil); n != 1 {
		t.Fatalf("first tick pushed %d, want 1", n)
	}
	if n := TickCreditExpiry(ctx, clock, alerts, quotas, nil, nil); n != 0 {
		t.Fatalf("second tick pushed %d, want 0", n)
	}
	count := func(eventKey string) int {
		var n int
		err := store.Read(func(q db.CoreConn) error {
			return scanRow(ctx, q, "SELECT COUNT(*) FROM supervisor_inbox WHERE event_key = ?", []any{eventKey}, &n)
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(CreditExpiryEventKey("c1")); got != 1 {
		t.Fatalf("c1 rows = %d, want 1", got)
	}
	if got := count(CreditExpiryEventKey("c2")); got != 0 {
		t.Fatalf("c2 rows = %d, want 0 (outside 24h)", got)
	}
	var kind, payload string
	err := store.Read(func(q db.CoreConn) error {
		return scanRow(ctx, q, "SELECT kind, payload_json FROM supervisor_inbox WHERE event_key = ?", []any{CreditExpiryEventKey("c1")}, &kind, &payload)
	})
	if err != nil {
		t.Fatal(err)
	}
	if kind != "ops_alert" || !strings.Contains(payload, "codex_reset_credit_expiring") || !strings.Contains(payload, CreditExpiryAction) || !strings.Contains(payload, `"subject":"mac_builder/codex:co0"`) {
		t.Fatalf("kind=%s payload=%s", kind, payload)
	}
}
