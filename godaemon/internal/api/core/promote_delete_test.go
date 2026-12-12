package core

import (
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
)

func TestExplicitChildDeleteCancelsPromoteProtectionInTheSoftDeleteTransaction(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("kid", "kid", "tok")
	e.exec("UPDATE bots SET managed_by='child' WHERE id='kid'")
	store := &intents.Store{Core: e.store}
	id, err := store.BeginPromote(e.ctx, "kid", "local", "boot", "", map[string]any{}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := intents.ProtectPromoteStopOn(e.ctx, q, "kid", "source-run", id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	ddl := func(stmt string) {
		t.Helper()
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ddl("CREATE TRIGGER reject_promote_clear BEFORE UPDATE ON supervisor_notes BEGIN SELECT RAISE(ABORT,'cannot clear'); END")
	if err := writeChildDelete(e.ctx, e.store, deleteChildBotSQL, "kid"); err == nil {
		t.Fatal("delete committed before protection could be cleared")
	}
	var deleted bool
	if err := e.conn.QueryRow("SELECT deleted_at IS NOT NULL FROM bots WHERE id='kid'").Scan(&deleted); err != nil || deleted {
		t.Fatalf("partial delete: deleted=%t err=%v", deleted, err)
	}
	ddl("DROP TRIGGER reject_promote_clear")
	if err := writeChildDelete(e.ctx, e.store, deleteChildBotSQL, "kid"); err != nil {
		t.Fatal(err)
	}
	if i, err := store.Get(e.ctx, id); err != nil || i == nil || i.Status != "abandoned" {
		t.Fatalf("explicit delete left the old intent able to resume: %v %v", i, err)
	}
	e.exec("UPDATE bots SET deleted_at=NULL WHERE id='kid'")
	if err := e.store.Read(func(q db.CoreConn) error {
		keep, err := intents.PromoteProtectedOn(e.ctx, q, "kid")
		if err != nil || keep {
			t.Fatalf("restored child inherited a cancelled promotion: keep=%t err=%v", keep, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
