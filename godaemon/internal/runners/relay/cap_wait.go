package relay

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type capWaitContextKey struct{}

func CapWaitContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, capWaitContextKey{}, true)
}

func IsCapWaitContext(ctx context.Context) bool {
	return ctx.Value(capWaitContextKey{}) == true
}

const (
	capUnreadableTag         = "api_cap_settings_unreadable"
	capUnreadableLegacy      = capUnreadableTag + "\n"
	capUnreadableWaitSecs    = 600
	capUnreadableSinceLayout = "2006-01-02T15:04:05.000Z"
	CapUnreadableFailReason  = capUnreadableTag + ":花費上限設定超過 10 分鐘讀不到，請求沒有送出、沒有花費，可以重送"

	sqlCapWaitRow     = "SELECT to_bot_id,error FROM relay_requests WHERE id=? AND state='pending' AND to_turn_id IS NULL"
	sqlCapWaitMark    = "UPDATE relay_requests SET error=? WHERE id=? AND state='pending' AND to_turn_id IS NULL"
	sqlCapWaitFail    = "UPDATE relay_requests SET state='failed',error=? WHERE id=? AND state='pending' AND to_turn_id IS NULL AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.client_request_id=?)"
	sqlCapReadableRow = "SELECT error FROM relay_requests WHERE id=? AND state='pending'"
	sqlCapReadableSet = "UPDATE relay_requests SET error=? WHERE id=? AND state='pending'"
)

func capUnreadableMarker(since string) string {
	return capUnreadableTag + "@" + since + "\n"
}

func splitCapMarker(text string) (since, rest string, ok bool) {
	if rest, ok := strings.CutPrefix(text, capUnreadableLegacy); ok {
		return "", rest, true
	}
	tail, ok := strings.CutPrefix(text, capUnreadableTag+"@")
	if !ok {
		return "", text, false
	}
	since, rest, ok = strings.Cut(tail, "\n")
	if !ok {
		return "", text, false
	}
	if _, err := time.Parse(capUnreadableSinceLayout, since); err != nil {
		since = ""
	}
	return since, rest, true
}

func isCapMarked(text string) bool {
	_, _, ok := splitCapMarker(text)
	return ok
}

func CapUnreadable(ctx context.Context, store *db.CoreStore, id string) error {
	var marked, failed bool
	err := store.Write(ctx, func(q db.CoreConn) error {
		var to string
		var prior sql.NullString
		found, err := scanOne(ctx, q, sqlCapWaitRow, []any{id}, &to, &prior)
		if err != nil || !found {
			return err
		}
		since, rest, waiting := splitCapMarker(prior.String)
		switch {
		case since != "" && since <= db.IsoIn(-capUnreadableWaitSecs):
			n, err := execN(ctx, q, sqlCapWaitFail, CapUnreadableFailReason, id, to, "relay-request:"+id)
			failed = n == 1
			return err
		case since != "":
			return nil
		}
		marked = !waiting
		_, err = q.ExecContext(ctx, sqlCapWaitMark, capUnreadableMarker(db.Now())+rest, id)
		return err
	})
	switch {
	case err != nil:
	case failed:
		slog.Warn("API bot request failed because the spending cap configuration stayed unreadable", "request", id, "reason", "cap_settings_unreadable", "wait_secs", capUnreadableWaitSecs)
	case marked:
		slog.Warn("API bot request is waiting because the spending cap configuration is unreadable", "request", id, "reason", "cap_settings_unreadable")
	}
	return err
}

func CapReadable(ctx context.Context, store *db.CoreStore, id string) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		var prior sql.NullString
		found, err := scanOne(ctx, q, sqlCapReadableRow, []any{id}, &prior)
		if err != nil || !found {
			return err
		}
		_, rest, waiting := splitCapMarker(prior.String)
		if !waiting {
			return nil
		}
		next := sql.NullString{String: rest, Valid: rest != ""}
		_, err = q.ExecContext(ctx, sqlCapReadableSet, next, id)
		return err
	})
}
