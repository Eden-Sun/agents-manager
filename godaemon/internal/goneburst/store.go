package goneburst

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type Store struct {
	DB   *db.CoreStore
	Emit func(ctx context.Context, kind string, payload map[string]any)
}

func (s Store) Who(ctx context.Context, runID string) (Who, bool) {
	var w Who
	found := false
	err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT bot_id FROM runs WHERE id = ?", runID)
		if err != nil {
			return err
		}
		var botID string
		ok := rows.Next()
		if ok {
			err = rows.Scan(db.StrictDests(&botID)...)
		} else {
			err = rows.Err()
		}
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
		if err != nil || !ok {
			return err
		}
		bot, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || bot == nil || bot.ManagedBy == "child" || bot.DeletedAt != nil {
			return err
		}
		host, err := db.BotHost(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		w, found = Who{BotID: bot.ID, Name: bot.Name, Host: host}, true
		return nil
	})
	return w, err == nil && found
}

func (s Store) Spans(ctx context.Context, since string) ([]Span, bool) {
	var spans []Span
	err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT opened_at, until, opened_by, reason, typeof(opened_at), typeof(until), typeof(opened_by), typeof(reason) FROM herdr_maintenance WHERE id = 1")
		if err != nil {
			return err
		}
		for rows.Next() {
			var opened, until string
			var by, reason sql.NullString
			var tOpened, tUntil, tBy, tReason string
			if err := rows.Scan(&opened, &until, &by, &reason, &tOpened, &tUntil, &tBy, &tReason); err != nil {
				rows.Close()
				return err
			}
			if err := errors.Join(textTypes(tOpened, tUntil, tBy, tReason), textCols(opened, until, by.String, reason.String)); err != nil {
				rows.Close()
				return err
			}
			spans = append(spans, Span{From: opened, To: until})
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		rows, err = q.QueryContext(ctx, "SELECT body, created_at, typeof(body), typeof(created_at) FROM supervisor_notes WHERE kind IN (?, ?, ?) AND created_at >= ? ORDER BY created_at LIMIT ?",
			CloseNotes[0], CloseNotes[1], CloseNotes[2], since, MaxCloseNotes)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var body, closedAt, tBody, tClosed string
			if err := rows.Scan(&body, &closedAt, &tBody, &tClosed); err != nil {
				return err
			}
			if err := errors.Join(textTypes(tBody, tClosed), textCols(body, closedAt)); err != nil {
				return err
			}
			v, _ := serdejson.DecodeAny(body)
			m, _ := v.(map[string]any)
			opened, ok1 := m["opened_at"].(string)
			until, ok2 := m["until"].(string)
			if !ok1 || !ok2 {
				continue
			}
			end := until
			if CmpTS(closedAt, until) < 0 {
				end = closedAt
			}
			spans = append(spans, Span{From: opened, To: end})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false
	}
	return spans, true
}

func (s Store) Push(ctx context.Context, host string, wave []Gone) error {
	extra, detail, action := AlertParts(host, wave)
	payload := supervisorinbox.OpsAlertPayload("agents_gone_burst", host, extra, detail, action)
	key := AlertKey(host, wave)
	_, inserted, err := supervisorinbox.PushOpsAlert(ctx, s.DB, key, nil, payload)
	if err != nil {
		return err
	}
	if !inserted {
		return nil
	}
	slog.Warn("several agents vanished at once; ops_alert queued", "host", host, "count", len(wave))
	if s.Emit != nil {
		s.Emit(ctx, "supervisor_changed", map[string]any{"ops_alert": key})
	}
	return nil
}

var errNotUTF8 = errors.New("text column is not valid UTF-8")

func textCols(cols ...string) error {
	for _, c := range cols {
		if !utf8.ValidString(c) {
			return errNotUTF8
		}
	}
	return nil
}

var errNotText = errors.New("column is not stored as TEXT")

func textTypes(types ...string) error {
	for _, t := range types {
		if t != "text" && t != "null" {
			return errNotText
		}
	}
	return nil
}

func CmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func AgeFrom(now func() time.Time) func(at string) time.Duration {
	return func(at string) time.Duration {
		t, ok := rstime.ParseRFC3339(at)
		if !ok {
			return 0
		}
		sec, nsec := t.Split()
		d := now().Sub(time.Unix(sec, int64(nsec)))
		if d < 0 {
			return 0
		}
		return d
	}
}
