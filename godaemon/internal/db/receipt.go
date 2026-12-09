package db

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type ReceiptKey struct {
	Session    string
	Bot        string
	Run        string
	Turn       string
	Generation int64
}

type ReceiptRow struct {
	Key       ReceiptKey
	Revision  int64
	Outcome   string
	FinalText *string
	State     string
	CreatedAt string
}

type ReceiptCursor struct {
	CreatedAt string
	Session   string
	Turn      string
}

type ReceiptSaveStatus string

const (
	ReceiptSaveInserted ReceiptSaveStatus = "inserted"
	ReceiptSaveExisting ReceiptSaveStatus = "existing"
	ReceiptSaveConflict ReceiptSaveStatus = "conflict"
	ReceiptSaveFenced   ReceiptSaveStatus = "fenced"
)

func receiptOwnerOn(ctx context.Context, q CoreConn, k ReceiptKey, revision int64, status, at string) (bool, error) {
	query := "SELECT EXISTS(SELECT 1 FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id JOIN runs r ON r.id=s.owner_run_id AND r.bot_id=b.id JOIN turns t ON t.id=s.owner_turn_id AND t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=b.id WHERE s.id=? AND b.id=? AND r.id=? AND t.id=? AND s.generation=? AND s.revision=? AND s.retired_at IS NULL AND COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', s.expires_at), s.expires_at)>? AND b.kind IN " +
		kinds.APISQLList +
		" AND b.deleted_at IS NULL AND r.state='running' AND t.status=? AND t.delivery='ok' AND NOT EXISTS(SELECT 1 FROM runs successor WHERE successor.bot_id=b.id AND successor.id!=r.id AND successor.state IN ('running','starting','stopping')))"
	return scanExists(ctx, q, query,
		k.Session, k.Bot, k.Run, k.Turn, k.Generation, revision, at, status)
}

func ReceiptOwnerOn(ctx context.Context, q CoreConn, k ReceiptKey, revision int64, status string) (bool, error) {
	return receiptOwnerOn(ctx, q, k, revision, status, Now())
}

func ReceiptSave(ctx context.Context, s *CoreStore, k ReceiptKey, revision int64, outcome string, finalText *string) (ReceiptSaveStatus, error) {
	status := ReceiptSaveFenced
	err := s.Write(ctx, func(q CoreConn) error {
		at := Now()
		live, err := receiptOwnerOn(ctx, q, k, revision, "in_flight", at)
		if err != nil || !live {
			return err
		}
		old, found, err := receiptFind(ctx, q, k.Session, k.Turn)
		if err != nil {
			return err
		}
		if found {
			same := old.Key.Bot == k.Bot && old.Key.Run == k.Run && old.Key.Generation == k.Generation &&
				old.Revision == revision && old.Outcome == outcome && textEqual(old.FinalText, finalText)
			status = ReceiptSaveConflict
			if same {
				status = ReceiptSaveExisting
			}
			return nil
		}
		if _, err := execN(ctx, q,
			"INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,created_at) VALUES(?,?,?,?,?,?,?,?,?)",
			k.Session, k.Bot, k.Run, k.Turn, k.Generation, revision, outcome, finalText, at); err != nil {
			return err
		}
		status = ReceiptSaveInserted
		return nil
	})
	return status, err
}

func textEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func receiptFind(ctx context.Context, q CoreConn, session, turn string) (ReceiptRow, bool, error) {
	var r ReceiptRow
	var text sql.NullString
	ok, err := scanOne(ctx, q,
		"SELECT session_id,bot_id,run_id,generation,revision,outcome,final_text FROM api_bot_join_receipts WHERE session_id=? AND turn_id=?",
		[]any{session, turn},
		&r.Key.Session, &r.Key.Bot, &r.Key.Run, &r.Key.Generation, &r.Revision, &r.Outcome, &text)
	if err != nil || !ok {
		return ReceiptRow{}, false, err
	}
	r.Key.Turn = turn
	r.FinalText = nullStr(text)
	return r, true, nil
}

func nullStr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func ReceiptMark(ctx context.Context, q CoreConn, r ReceiptRow, state string) (bool, error) {
	res, err := q.ExecContext(ctx,
		"UPDATE api_bot_join_receipts SET state=?,processed_at=? WHERE session_id=? AND bot_id=? AND run_id=? AND turn_id=? AND generation=? AND revision=? AND outcome=? AND final_text IS ? AND state='pending'",
		state, Now(), r.Key.Session, r.Key.Bot, r.Key.Run, r.Key.Turn, r.Key.Generation, r.Revision, r.Outcome, r.FinalText)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func ReceiptMatches(ctx context.Context, q CoreConn, r ReceiptRow, state string) (bool, error) {
	return scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM api_bot_join_receipts WHERE session_id=? AND bot_id=? AND run_id=? AND turn_id=? AND generation=? AND revision=? AND outcome=? AND final_text IS ? AND state=?)",
		r.Key.Session, r.Key.Bot, r.Key.Run, r.Key.Turn, r.Key.Generation, r.Revision, r.Outcome, r.FinalText, state)
}

func ReceiptFenceStale(ctx context.Context, s *CoreStore, r ReceiptRow) error {
	return s.Write(ctx, func(q CoreConn) error {
		pending, err := ReceiptMatches(ctx, q, r, "pending")
		if err != nil || !pending {
			return err
		}
		live, err := receiptOwnerOn(ctx, q, r.Key, r.Revision, "in_flight", Now())
		if err != nil || live {
			return err
		}
		_, err = ReceiptMark(ctx, q, r, "fenced")
		return err
	})
}

func ReceiptLoad(ctx context.Context, q CoreConn, k ReceiptKey) (ReceiptRow, bool, error) {
	var r ReceiptRow
	var text sql.NullString
	ok, err := scanOne(ctx, q,
		"SELECT revision,outcome,final_text,state FROM api_bot_join_receipts WHERE session_id=? AND bot_id=? AND run_id=? AND turn_id=? AND generation=?",
		[]any{k.Session, k.Bot, k.Run, k.Turn, k.Generation},
		&r.Revision, &r.Outcome, &text, &r.State)
	if err != nil || !ok {
		return ReceiptRow{}, false, err
	}
	r.Key = k
	r.FinalText = nullStr(text)
	return r, true, nil
}

func ReceiptStartupPage(ctx context.Context, q CoreConn, after *ReceiptCursor, limit int) ([]ReceiptRow, *ReceiptCursor, error) {
	var afterAt, afterSession, afterTurn any
	if after != nil {
		afterAt, afterSession, afterTurn = after.CreatedAt, after.Session, after.Turn
	}
	rs, err := q.QueryContext(ctx,
		"SELECT session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at FROM api_bot_join_receipts WHERE state IN ('pending','applied') AND (? IS NULL OR (created_at,session_id,turn_id) > (?,?,?)) ORDER BY created_at,session_id,turn_id LIMIT ?",
		afterAt, afterAt, afterSession, afterTurn, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rs.Close()
	var rows []ReceiptRow
	for rs.Next() {
		var r ReceiptRow
		var text sql.NullString
		if err := rs.Scan(&r.Key.Session, &r.Key.Bot, &r.Key.Run, &r.Key.Turn, &r.Key.Generation,
			&r.Revision, &r.Outcome, &text, &r.State, &r.CreatedAt); err != nil {
			return nil, nil, err
		}
		r.FinalText = nullStr(text)
		rows = append(rows, r)
	}
	if err := rs.Err(); err != nil {
		return nil, nil, err
	}
	var next *ReceiptCursor
	if len(rows) == limit && limit > 0 {
		last := rows[len(rows)-1]
		next = &ReceiptCursor{CreatedAt: last.CreatedAt, Session: last.Key.Session, Turn: last.Key.Turn}
	}
	return rows, next, nil
}
