package health

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	selectUnclassifiedInbox = `SELECT i.id, i.kind, i.payload_json, a.review_role, i.created_at, i.bot_id
           FROM supervisor_inbox i LEFT JOIN supervisor_assignments a ON a.id = i.assignment_id
          WHERE i.role IS NULL
          ORDER BY i.created_at ASC, i.rowid ASC`

	repeatsRecentWakeTemplate = `SELECT 1 FROM supervisor_inbox
          WHERE kind=?1 AND id<>?2 AND wake=1
            AND COALESCE(bot_id,'')=?3
            AND COALESCE(json_extract(payload_json,'$.source'),'')=?4
            AND COALESCE(json_extract(payload_json,'$.reason'),'')=?5
            AND COALESCE(json_extract(payload_json,'$.subject'),'')=?6
            AND {ts} >= ?7 AND {ts} <= ?8
          LIMIT 1`

	setInboxRoleWake = `UPDATE supervisor_inbox SET role=?, wake=? WHERE id=? AND role IS NULL`
)

const repeatWakeBackoffSecs = 12 * 3600

func tsSQL(col string) string {
	return "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', " + col + "), " + col + ")"
}

func repeatBackoffKind(kind string) bool {
	return kind == "ops_alert"
}

type unclassified struct {
	id         string
	kind       string
	payload    string
	reviewRole *string
	createdAt  string
	botID      *string
}

func Classify(ctx context.Context, s *db.CoreStore) (int, error) {
	var rows []unclassified
	err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, selectUnclassifiedInbox)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var u unclassified
			if err := r.Scan(db.StrictDests(&u.id, &u.kind, &u.payload, &u.reviewRole, &u.createdAt, &u.botID)...); err != nil {
				return err
			}
			rows = append(rows, u)
		}
		return r.Err()
	})
	if err != nil {
		return 0, err
	}
	for _, u := range rows {
		payload := map[string]any{}
		if err := serdejson.Unmarshal([]byte(u.payload), &payload); err != nil || payload == nil {
			payload = map[string]any{}
		}
		rt := RouteEvent(u.kind, payload, u.reviewRole)
		if rt.Wake && repeatBackoffKind(u.kind) {
			repeat, err := repeatsRecentWake(ctx, s, u.id, u.kind, payload, u.botID, u.createdAt)
			if err != nil {
				return 0, err
			}
			if repeat {
				rt.Wake = false
			}
		}
		if err := s.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, setInboxRoleWake, rt.Role.AsStr(), boolInt(rt.Wake), u.id)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func repeatsRecentWake(ctx context.Context, s *db.CoreStore, id, kind string, payload map[string]any, botID *string, createdAt string) (bool, error) {
	at, ok := rstime.ParseRFC3339(createdAt)
	if !ok {
		return false, nil
	}
	since := at.Instant.Add(-repeatWakeBackoffSecs * time.Second).UTC().Format(isoLayout)
	field := func(k string) string { return strDefault(payload, "", k) }
	bot := ""
	if botID != nil {
		bot = *botID
	}
	stmt := strings.ReplaceAll(repeatsRecentWakeTemplate, "{ts}", tsSQL("created_at"))
	hit := false
	err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, stmt, kind, id, bot, field("source"), field("reason"), field("subject"), since, at.Instant.UTC().Format(isoLayout))
		if err != nil {
			return err
		}
		defer r.Close()
		hit = r.Next()
		return r.Err()
	})
	return hit, err
}
