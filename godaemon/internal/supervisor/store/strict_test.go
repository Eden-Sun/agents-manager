package store

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestSupervisorRowReadsRejectBlobColumnsLikeSqlx(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	execT(t, ctx, s, "UPDATE supervisors SET summary=X'78' WHERE id=?", SupervisorID)
	if _, err := GetOrInit(ctx, s); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("supervisor row with a BLOB summary: %v, want ErrColumnDecode", err)
	}
	execT(t, ctx, s, "UPDATE supervisors SET summary=NULL WHERE id=?", SupervisorID)
	if sup := mustGet(t, ctx, s); sup.Summary != nil {
		t.Fatalf("NULL summary = %v", sup.Summary)
	}

	execT(t, ctx, s, `INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES ('d1',?,'approval_decision',CAST(X'FF' AS TEXT),1,?)`, SupervisorID, db.Now())
	if _, err := ApprovalDecisions(ctx, s); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("decision note with invalid UTF-8: %v, want ErrColumnDecode", err)
	}
}
