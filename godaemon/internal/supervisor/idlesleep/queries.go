package idlesleep

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
)

const lastActivitySQL = `SELECT MAX(ts) FROM (
           SELECT MAX(COALESCE(completed_at, created_at)) AS ts FROM turns WHERE conversation_id = ?1
           UNION ALL SELECT MAX(created_at) FROM messages WHERE conversation_id = ?1
           UNION ALL SELECT ?2
         )`

const liveChildrenSQL = `SELECT COUNT(*) FROM bots b JOIN runs r ON r.bot_id = b.id
          WHERE b.parent_bot_id = ? AND b.managed_by = 'child' AND b.deleted_at IS NULL
            AND r.state IN ('starting','running','stopping')`

const markAsleepSQL = `INSERT INTO bot_sleeps (bot_id, native_session_id, idle_minutes, reason, slept_at)
         VALUES (?,?,?,'idle',?)
         ON CONFLICT(bot_id) DO UPDATE SET
           native_session_id=excluded.native_session_id,
           idle_minutes=excluded.idle_minutes,
           slept_at=excluded.slept_at`

const validSleepMarkersSQL = `WITH qualifying AS (
           SELECT r.bot_id, julianday(r.started_at) AS started FROM runs r
           WHERE (?1 IS NULL OR r.bot_id = ?1)
           AND (r.state IN ('running', 'stopping', 'stopped') OR
                (r.state = 'exited' AND EXISTS (
                    SELECT 1 FROM turns t WHERE t.run_id = r.id AND
                    (t.delivered_at IS NOT NULL OR t.delivery IN ('ok', 'unverified')))))
         ), latest AS (
           SELECT bot_id, MAX(started) AS started FROM qualifying GROUP BY bot_id
         )
         SELECT s.bot_id, s.slept_at, s.idle_minutes, s.native_session_id
         FROM bot_sleeps s
         JOIN bots b ON b.id = s.bot_id AND b.deleted_at IS NULL
         LEFT JOIN latest l ON l.bot_id = s.bot_id
         WHERE (?1 IS NULL OR s.bot_id = ?1)
         AND COALESCE(l.started > julianday(s.slept_at), 0) = 0`

func scalar[T any](ctx context.Context, s *db.CoreStore, query string, args ...any) (T, error) {
	var out T
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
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
		if err := rows.Scan(db.StrictDests(&out)...); err != nil {
			return err
		}
		return rows.Err()
	})
	return out, err
}

func lastActivity(ctx context.Context, s *db.CoreStore, botID string, run db.Run) (string, error) {
	conv, err := db.EnsureConversationID(ctx, s, botID)
	if err != nil {
		return "", err
	}
	latest, err := scalar[sql.NullString](ctx, s, lastActivitySQL, conv, run.StartedAt)
	if err != nil {
		return "", err
	}
	if !latest.Valid {
		return "", errors.New("the activity query returned no timestamp")
	}
	return latest.String, nil
}

func supervisorBotIDs(ctx context.Context, s *db.CoreStore) (map[string]bool, error) {
	out := map[string]bool{}
	for _, query := range []string{"SELECT bot_id FROM supervisors", "SELECT bot_id FROM supervisor_roles"} {
		err := s.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, query)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id sql.NullString
				if err := rows.Scan(db.StrictDests(&id)...); err != nil {
					return err
				}
				if id.Valid && id.String != "" {
					out[id.String] = true
				}
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func OpenAssignmentStatuses() []string {
	var out []string
	for _, st := range assignmentstate.All {
		if !assignmentstate.IsTerminal(st) {
			out = append(out, st)
		}
	}
	return out
}

func hasOpenAssignment(ctx context.Context, s *db.CoreStore, botID string) (bool, error) {
	open := OpenAssignmentStatuses()
	marks := strings.TrimSuffix(strings.Repeat("?,", len(open)), ",")
	args := []any{botID}
	for _, st := range open {
		args = append(args, st)
	}
	n, err := scalar[int64](ctx, s, "SELECT COUNT(*) FROM supervisor_assignments WHERE target_bot_id = ? AND status IN ("+marks+")", args...)
	return n > 0, err
}

func hasLiveChildren(ctx context.Context, s *db.CoreStore, botID string) (bool, error) {
	n, err := scalar[int64](ctx, s, liveChildrenSQL, botID)
	return n > 0, err
}

func markAsleep(ctx context.Context, s *db.CoreStore, c Cand, session *string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, markAsleepSQL, c.BotID, session, c.IdleMinutes, db.Now())
		return err
	})
}

func clearAsleep(ctx context.Context, s *db.CoreStore, botID string) {
	_ = s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM bot_sleeps WHERE bot_id = ?", botID)
		return err
	})
}

type SleepMarker struct {
	BotID       string
	SleptAt     string
	IdleMinutes int64
	Session     *string
}

func validSleepMarkers(ctx context.Context, s *db.CoreStore, botID *string) ([]SleepMarker, error) {
	var out []SleepMarker
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, validSleepMarkersSQL, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m SleepMarker
			var sid sql.NullString
			if err := rows.Scan(db.StrictDests(&m.BotID, &m.SleptAt, &m.IdleMinutes, &sid)...); err != nil {
				return err
			}
			if sid.Valid {
				v := sid.String
				m.Session = &v
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

func readAsleep(ctx context.Context, s *db.CoreStore, botID string) (*SleepMarker, error) {
	ms, err := validSleepMarkers(ctx, s, &botID)
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	m := ms[len(ms)-1]
	return &m, nil
}

type Asleep struct {
	Since       string
	IdleMinutes int64
}

func AllAsleep(ctx context.Context, s *db.CoreStore) map[string]Asleep {
	out := map[string]Asleep{}
	ms, err := validSleepMarkers(ctx, s, nil)
	if err != nil {
		return out
	}
	for _, m := range ms {
		out[m.BotID] = Asleep{Since: m.SleptAt, IdleMinutes: m.IdleMinutes}
	}
	return out
}

func AsleepJSON(marker *Asleep, run *db.Run) map[string]any {
	if run != nil && run.State != "stopping" {
		return nil
	}
	if marker == nil {
		return nil
	}
	return map[string]any{"since": marker.Since, "idle_minutes": marker.IdleMinutes}
}
