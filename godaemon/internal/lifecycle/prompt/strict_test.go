package prompt

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestPromptReadsRejectUndecodableColumnsLikeSqlx(t *testing.T) {
	store := newStore(t, "")
	exec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (X'7431','c','web','in_flight','unknown','t')")
	err := store.Read(func(q db.CoreConn) error {
		_, err := messageIDs(testCtx, q, unknownSQL, "c")
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a BLOB turn id: %v, want ErrColumnDecode", err)
	}

	exec(t, store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t2','c','web','queued','pending','t')")
	exec(t, store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m2','c','t2','user',CAST(X'FF' AS TEXT),'web','t')")
	var prev string
	var prevReply *string
	err = store.Read(func(q db.CoreConn) error {
		return queryRow(testCtx, q, sameTextSQL, []any{"t2"}, &prev, &prevReply)
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a message body that is not UTF-8: %v, want ErrColumnDecode", err)
	}

	exec(t, store, "UPDATE messages SET content='hi' WHERE id='m2'")
	if err := store.Read(func(q db.CoreConn) error {
		return queryRow(testCtx, q, sameTextSQL, []any{"t2"}, &prev, &prevReply)
	}); err != nil || prev != "hi" || prevReply != nil {
		t.Fatalf("decoded = %q %v %v", prev, prevReply, err)
	}
}
