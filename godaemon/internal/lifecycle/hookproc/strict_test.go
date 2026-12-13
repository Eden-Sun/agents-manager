package hookproc

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestHookReadsRejectUndecodableTextLikeSqlx(t *testing.T) {
	e := setup(t)
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','cc','tx','user',X'6869','hook','2026-12-09T10:00:00.000Z')")
	err := e.p.read(func(q db.CoreConn) error {
		_, err := column(ctx, q, "SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at", "tx")
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a BLOB message body: %v, want ErrColumnDecode", err)
	}
	e.sql("UPDATE messages SET content=CAST(X'FF' AS TEXT) WHERE id='m1'")
	err = e.p.read(func(q db.CoreConn) error {
		_, err := upgradeClippedUserMessage(ctx, q, "tx", "hello")
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a message body that is not UTF-8: %v, want ErrColumnDecode", err)
	}
	e.sql("UPDATE messages SET content='hi' WHERE id='m1'")
	err = e.p.read(func(q db.CoreConn) error {
		got, err := column(ctx, q, "SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at", "tx")
		if err == nil && (len(got) != 1 || got[0] != "hi") {
			t.Fatalf("decoded rows = %q", got)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
