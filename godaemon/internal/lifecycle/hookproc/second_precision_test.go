package hookproc

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestASecondPrecisionHookStampIsComparedAsATimeNotAsText(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, delivered_at, completed_at, created_at)
VALUES ('done','cg','rg','web','completed','ok',1,'2026-12-01T10:00:06.000Z','2026-12-01T10:00:07.900Z','2026-12-01T10:00:06.000Z')`)
	late, err := submitIsLate(ctx, e.raw, db.Run{ID: "rg"}, "2026-12-01T10:00:07Z", nil)
	if err != nil || !late {
		t.Fatalf("a turn closed later in the same second must count as closed after the submit: %v, %v", late, err)
	}
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, delivered_at, created_at)
VALUES ('next','cg','rg','web','in_flight','ok',0,'2026-12-01T10:00:09.300Z','2026-12-01T10:00:09.000Z')`)
	stamp := "2026-12-01T10:00:09Z"
	if err := e.p.confirmDeliveryByToolUse(ctx, db.Run{ID: "rg"}, &stamp); err != nil {
		t.Fatal(err)
	}
	if e.verified("next") != "0" {
		t.Fatal("a tool use stamped before the delivery verified it")
	}
	stamp = "2026-12-01T10:00:10Z"
	if err := e.p.confirmDeliveryByToolUse(ctx, db.Run{ID: "rg"}, &stamp); err != nil || e.verified("next") != "1" {
		t.Fatal("a tool use after the delivery must verify it", err, e.verified("next"))
	}
}
