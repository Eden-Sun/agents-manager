package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const isoLayout = "2006-01-02T15:04:05.000Z"

func queryAll[T any](ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scanStruct[T](rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

func queryFirst[T any](ctx context.Context, q db.CoreConn, stmt string, args ...any) (*T, error) {
	all, err := queryAll[T](ctx, q, stmt, args...)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &all[0], nil
}

func CmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func NewToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func tsSQL(col string) string {
	return "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', " + col + "), " + col + ")"
}

const apiKindsSQL = "('claude-api','openai-api')"

const deliveryCriticalPredicate = `(t.status IN ('queued','in_flight') AND ((t.status='queued'
                       AND COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', t.created_at), t.created_at) > strftime('%Y-%m-%dT%H:%M:%fZ','now','-60 seconds')
                       AND EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = c.bot_id
                       AND r.state IN ('starting','running','stopping') AND r.agent_status NOT IN ('blocked','working'))
                       AND NOT (t.quota_hold IS NOT NULL AND json_valid(t.quota_hold)
                         AND (json_extract(CASE WHEN json_valid(t.quota_hold) THEN t.quota_hold END, '$.until') IS NULL
                           OR COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', json_extract(CASE WHEN json_valid(t.quota_hold) THEN t.quota_hold END, '$.until')),
                                       json_extract(CASE WHEN json_valid(t.quota_hold) THEN t.quota_hold END, '$.until'))
                               > strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))))
      OR (t.status='in_flight' AND t.delivery='pending'
          AND COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', t.created_at), t.created_at) > strftime('%Y-%m-%dT%H:%M:%fZ','now','-60 seconds')
          AND NOT EXISTS (SELECT 1 FROM bots b WHERE b.id=c.bot_id AND b.kind IN ` + apiKindsSQL + `))
      OR (t.status='in_flight' AND EXISTS (SELECT 1 FROM bots b WHERE b.id=c.bot_id AND b.kind IN ` + apiKindsSQL + `)
          AND EXISTS (SELECT 1 FROM runs r WHERE r.id=t.run_id AND r.state='running')
          AND t.created_at > strftime('%Y-%m-%dT%H:%M:%fZ','now','-15 minutes'))))`

func deliveryCriticalAnywhereSQL() string {
	return "SELECT 1 FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE " + deliveryCriticalPredicate + " LIMIT 1"
}

func deliveryCriticalExceptSQL() string {
	return "SELECT 1 FROM turns t JOIN conversations c ON c.id = t.conversation_id\n          WHERE (c.bot_id <> ? OR EXISTS (SELECT 1 FROM bots b WHERE b.id=c.bot_id AND b.kind IN " + apiKindsSQL + ")) AND (" + deliveryCriticalPredicate + ") LIMIT 1"
}

func deliveryCriticalForBotSQL() string {
	return "SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n          WHERE c.bot_id = ? AND (" + deliveryCriticalPredicate + ") LIMIT 1"
}

func FirstApproval(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*Approval, error) {
	return queryFirst[Approval](ctx, q, stmt, args...)
}

func TsSQL(col string) string { return tsSQL(col) }
