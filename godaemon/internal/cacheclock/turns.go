package cacheclock

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

const lastTurnTemplate = `SELECT c.bot_id, t.status, t.completed_at,
       NULLIF((SELECT CASE WHEN mk > COALESCE(w, '') THEN mk END FROM (
                 SELECT (SELECT MAX(COALESCE(k.completed_at, k.created_at)) FROM turns k
                          WHERE k.conversation_id = c.id AND {kw_k}
                            AND k.status IN ('in_flight','completed','completed_fallback')) AS mk,
                        (SELECT MAX(m.created_at) FROM messages m
                          WHERE m.conversation_id = c.id AND m.role = 'system' AND {note}) AS w)), '') AS kept_warm_at,
       COALESCE(CASE WHEN t.status IN ('completed','completed_fallback') AND {compact_command} THEN t.completed_at END,
         (SELECT NULLIF(MAX(m.created_at), '') FROM messages m WHERE m.conversation_id = c.id AND m.role = 'system' AND {manual_note}
          AND m.created_at > t.created_at)) AS compacted_at,
       (SELECT NULLIF(MAX(m.created_at), '') FROM messages m WHERE m.conversation_id = c.id AND m.role = 'system' AND {system_note}
          AND m.created_at > t.created_at) AS system_compacted_at,
       t.cache_ttl_secs AS cache_ttl_secs,
       EXISTS(SELECT 1 FROM keep_warm_skip s WHERE s.bot_id = c.bot_id) AS keep_warm_skip,
       (SELECT CASE WHEN kr > COALESCE(ur, 0) THEN ka END FROM (
          SELECT kr, ka, (SELECT MAX(u.rowid) FROM turns u WHERE u.conversation_id = c.id
                            AND (u.client_request_id IS NULL OR NOT {kw_u})) AS ur
            FROM (SELECT k.rowid AS kr, COALESCE(k.completed_at, k.created_at) AS ka FROM turns k
                   WHERE k.conversation_id = c.id AND {kw_k} AND k.status IN ('completed','completed_fallback')
                   ORDER BY k.rowid DESC LIMIT 1))) AS keep_warm_replied_at,
       {compact_command} AS compact_command
     FROM conversations c
     JOIN turns t ON t.id = (SELECT id FROM turns WHERE conversation_id = c.id AND status != 'queued'
                              AND NOT (status = 'failed' AND delivery = 'failed')
                              AND (client_request_id IS NULL OR NOT {kw_t})
                              ORDER BY created_at DESC, rowid DESC LIMIT 1)`

const compactCommandSQL = `(trim(COALESCE(t.prompt_text, '')) = '/compact' OR trim(COALESCE(t.prompt_text, '')) LIKE '/compact %'
         OR EXISTS(SELECT 1 FROM messages u WHERE u.turn_id = t.id AND u.role = 'user'
           AND (trim(u.content) = '/compact' OR trim(u.content) LIKE '/compact %')))`

var lastTurnQuery = strings.NewReplacer(
	"{compact_command}", compactCommandSQL,
	"{kw_k}", db.KeepWarmCridSQL("k.client_request_id"),
	"{kw_u}", db.KeepWarmCridSQL("u.client_request_id"),
	"{kw_t}", db.KeepWarmCridSQL("client_request_id"),
	"{note}", db.WarmCompactNoteSQL("m.content"),
	"{manual_note}", db.ManualOrWarmCompactNoteSQL("m.content"),
	"{system_note}", db.SystemCompactNoteSQL("m.content"),
).Replace(lastTurnTemplate)

func LastTurnsByBot(ctx context.Context, q Querier) (map[string]LastTurn, error) {
	rows, err := q.QueryContext(ctx, lastTurnQuery+" WHERE c.bot_id NOT IN (SELECT id FROM bots WHERE deleted_at IS NOT NULL)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]LastTurn{}
	for rows.Next() {
		bot, last, err := scanLastTurn(rows)
		if err != nil {
			return nil, err
		}
		out[bot] = last
	}
	return out, rows.Err()
}

func LastTurnForBot(ctx context.Context, q Querier, botID string) (*LastTurn, error) {
	rows, err := q.QueryContext(ctx, lastTurnQuery+" WHERE c.bot_id = ?", botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	_, last, err := scanLastTurn(rows)
	if err != nil {
		return nil, err
	}
	return &last, nil
}

func KeepWarmRoundsSince(ctx context.Context, q Querier, botID, anchor string) (int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND t.status IN ('completed','completed_fallback') AND t.created_at > ? AND `+db.KeepWarmCridSQL("t.client_request_id"), botID, anchor)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return 0, err
		}
	}
	return n, rows.Err()
}

func scanLastTurn(rows *sql.Rows) (string, LastTurn, error) {
	var bot, status string
	var completed, keptWarm, compacted, systemCompacted, repliedAt sql.NullString
	var ttl sql.NullInt64
	var skip, compactCommand int64
	if err := rows.Scan(db.StrictDests(&bot, &status, &completed, &keptWarm, &compacted, &systemCompacted, &ttl, &skip, &repliedAt, &compactCommand)...); err != nil {
		return "", LastTurn{}, err
	}
	last := LastTurn{
		Status:            status,
		CompletedAt:       nullableString(completed),
		KeptWarmAt:        nullableString(keptWarm),
		KeepWarmSkip:      skip != 0,
		KeepWarmRepliedAt: nullableString(repliedAt),
		CompactedAt:       nullableString(compacted),
		SystemCompactedAt: nullableString(systemCompacted),
		CompactCommand:    compactCommand != 0,
	}
	if ttl.Valid {
		v := ttl.Int64
		last.CacheTTLSecs = &v
	}
	return bot, last, nil
}

func nullableString(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func IsKeepWarmReply(ctx context.Context, q Querier, botID, at string) (bool, error) {
	t, ok := rstime.ParseRFC3339(at)
	if !ok {
		return false, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT t.created_at, t.completed_at FROM turns t JOIN conversations c ON c.id = t.conversation_id\n          WHERE c.bot_id = ? AND "+db.KeepWarmCridSQL("t.client_request_id"), botID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var created string
		var completed sql.NullString
		if err := rows.Scan(db.StrictDests(&created, &completed)...); err != nil {
			return false, err
		}
		if inKeepWarmWindow(t, created, completed) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func inKeepWarmWindow(at rstime.Time, created string, completed sql.NullString) bool {
	c, ok := rstime.ParseRFC3339(created)
	if !ok {
		return false
	}
	if at.Compare(c.Add(-compactSkew)) < 0 {
		return false
	}
	if completed.Valid {
		if done, ok := rstime.ParseRFC3339(completed.String); ok {
			return at.Compare(done.Add(compactSkew)) <= 0
		}
	}
	return at.Compare(c.Add(15*time.Minute)) <= 0
}

func (c *Clock) RecordAgyTranscript(ctx context.Context, q Querier, botID, runID, at string) error {
	keepWarm, err := IsKeepWarmReply(ctx, q, botID, at)
	if err != nil {
		return err
	}
	if !keepWarm {
		c.OnAgyTranscript(runID, at)
	}
	return nil
}
