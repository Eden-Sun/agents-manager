package dueactions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	sample = 20

	FailingAttempts = 3
	PerKind         = 50
)

var ErrUnwired = errors.New("due actions: the core store is not wired")

type DueAction struct {
	Kind      string
	EntityID  string
	DueAt     *string
	Attempts  int64
	LastError *string
}

type actionJSON struct {
	Kind      string  `json:"kind"`
	EntityID  string  `json:"entity_id"`
	DueAt     *string `json:"due_at"`
	Overdue   bool    `json:"overdue"`
	Attempts  int64   `json:"attempts"`
	LastError *string `json:"last_error"`
}

func (a DueAction) json(now string) actionJSON {
	return actionJSON{
		Kind: a.Kind, EntityID: a.EntityID, DueAt: a.DueAt,
		Overdue:  a.DueAt != nil && store.CmpTS(*a.DueAt, now) <= 0,
		Attempts: a.Attempts, LastError: a.LastError,
	}
}

type source struct {
	kind     string
	from     string
	id       string
	due      string
	attempts string
	error    string
	filter   string
}

var sources = []source{
	{
		kind:     "queue_retry",
		from:     "turns t",
		id:       "t.id",
		due:      "t.next_flush_at",
		attempts: "t.flush_retries",
		error:    "NULL",
		filter:   "t.status = 'queued'",
	},
	{
		kind:     "assignment_retry",
		from:     "supervisor_assignments",
		id:       "id",
		due:      "next_attempt_at",
		attempts: "attempts",
		error:    "error",
		filter:   "next_attempt_at IS NOT NULL AND status IN ({open}) AND status != 'quota_blocked'",
	},
	{
		kind:     "quota_resume",
		from:     "supervisor_assignments",
		id:       "id",
		due:      "resume_at",
		attempts: "attempts",
		error:    "error",
		filter:   "status = 'quota_blocked'",
	},
	{
		kind:     "responder_notify",
		from:     "supervisor_inbox",
		id:       "id",
		due:      "notify_next_at",
		attempts: "notify_attempts",
		error:    "NULL",
		filter:   "notify_next_at IS NOT NULL AND state != 'handled'",
	},
	{
		kind:     "supervisor_watchdog",
		from:     "supervisors",
		id:       "id",
		due:      "watchdog_next_at",
		attempts: "watchdog_attempts",
		error:    "NULL",
		filter:   "watchdog_next_at IS NOT NULL",
	},
	{
		kind:     "remote_bot_dir_purge",
		from:     "remote_bot_dir_purges",
		id:       "bot_id || '@' || host",
		due:      "next_attempt_at",
		attempts: "attempts",
		error:    "last_error",
		filter:   "purged_at IS NULL AND attempts > 0",
	},
	{
		kind:     "intent",
		from:     "intents",
		id:       "id",
		due:      "expires_at",
		attempts: "attempts",
		error:    "last_error",
		filter:   "status IN ('pending','running')",
	},
	{
		kind:     "hook_event",
		from:     "hook_events",
		id:       "id",
		due:      "next_attempt_at",
		attempts: "attempts",
		error:    "last_error",
		filter:   "processed_at IS NULL",
	},
}

func (s source) filterSQL() string {
	return strings.ReplaceAll(s.filter, "{open}", supervisorinbox.SQLList(supervisorinbox.OpenStates))
}

func (s source) selectSQL() string {
	return "SELECT '" + s.kind + "' AS kind, " + s.id + " AS entity_id, " + s.due + " AS due_at, " + s.attempts + " AS attempts, " + s.error + " AS last_error\n" +
		"             FROM " + s.from + " WHERE " + s.filterSQL()
}

func (s source) countSQL() string {
	return "SELECT COUNT(*),\n" +
		"                    COALESCE(SUM(CASE WHEN " + s.due + " IS NOT NULL AND " + store.TsSQL(s.due) + " <= ? THEN 1 ELSE 0 END), 0),\n" +
		"                    COALESCE(SUM(CASE WHEN " + s.attempts + " >= ? THEN 1 ELSE 0 END), 0)\n" +
		"             FROM " + s.from + " WHERE " + s.filterSQL()
}

type Counts struct {
	Pending int64 `json:"pending"`
	Overdue int64 `json:"overdue"`
	Failing int64 `json:"failing"`
}

func query(ctx context.Context, s *db.CoreStore, stmt string, args ...any) ([]DueAction, error) {
	if s == nil {
		return nil, ErrUnwired
	}
	var out []DueAction
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a DueAction
			if err := rows.Scan(db.StrictDests(&a.Kind, &a.EntityID, &a.DueAt, &a.Attempts, &a.LastError)...); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

func CountsByKind(ctx context.Context, s *db.CoreStore) (map[string]Counts, error) {
	if s == nil {
		return nil, ErrUnwired
	}
	now := db.Now()
	out := make(map[string]Counts, len(sources))
	for _, src := range sources {
		var c Counts
		if err := s.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, src.countSQL(), now, FailingAttempts)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				return errors.Join(rows.Err(), sql.ErrNoRows)
			}
			if err := rows.Scan(db.StrictDests(&c.Pending, &c.Overdue, &c.Failing)...); err != nil {
				return err
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
		out[src.kind] = c
	}
	return out, nil
}

func Soonest(ctx context.Context, s *db.CoreStore) (*DueAction, error) {
	var best *DueAction
	for _, src := range sources {
		rows, err := query(ctx, s, src.selectSQL()+" AND "+src.due+" IS NOT NULL ORDER BY "+store.TsSQL(src.due)+" LIMIT 1")
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			continue
		}
		r := rows[0]
		if best == nil || best.DueAt == nil || r.DueAt != nil && store.CmpTS(*r.DueAt, *best.DueAt) < 0 {
			best = &r
		}
	}
	return best, nil
}

func FailingSample(ctx context.Context, s *db.CoreStore, limit int) ([]DueAction, error) {
	var out []DueAction
	for _, src := range sources {
		rows, err := query(ctx, s, src.selectSQL()+" AND "+src.attempts+" >= ? ORDER BY "+src.attempts+" DESC LIMIT ?", FailingAttempts, limit)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	slices.SortStableFunc(out, func(a, b DueAction) int {
		switch {
		case a.Attempts > b.Attempts:
			return -1
		case a.Attempts < b.Attempts:
			return 1
		}
		return 0
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func Pending(ctx context.Context, s *db.CoreStore) ([]DueAction, error) {
	var out []DueAction
	for _, src := range sources {
		rows, err := query(ctx, s, src.selectSQL()+" ORDER BY COALESCE("+store.TsSQL(src.due)+", '') LIMIT ?", PerKind)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	slices.SortStableFunc(out, func(a, b DueAction) int {
		switch {
		case a.DueAt != nil && b.DueAt != nil:
			return store.CmpTS(*a.DueAt, *b.DueAt)
		case a.DueAt != nil:
			return -1
		case b.DueAt != nil:
			return 1
		}
		return 0
	})
	return out, nil
}

type snapshotJSON struct {
	Pending        int64             `json:"pending"`
	Overdue        int64             `json:"overdue"`
	Failing        int64             `json:"failing"`
	ByKind         map[string]Counts `json:"by_kind"`
	Soonest        *actionJSON       `json:"soonest"`
	Items          []actionJSON      `json:"items"`
	ItemsTruncated bool              `json:"items_truncated"`
}

func Snapshot(ctx context.Context, s *db.CoreStore) (json.RawMessage, error) {
	if s == nil {
		return nil, ErrUnwired
	}
	byKind, soon, items, err := read(ctx, s)
	if err != nil {
		slog.Warn("cannot read due actions", "error", err)
		return json.RawMessage("null"), nil
	}
	now := db.Now()
	out := snapshotJSON{ByKind: byKind, Items: make([]actionJSON, 0, len(items))}
	for _, c := range byKind {
		out.Pending += c.Pending
		out.Overdue += c.Overdue
		out.Failing += c.Failing
	}
	if soon != nil {
		v := soon.json(now)
		out.Soonest = &v
	}
	for _, a := range items {
		out.Items = append(out.Items, a.json(now))
	}
	out.ItemsTruncated = out.Failing > int64(len(items))
	return serdejson.MarshalSorted(out)
}

func read(ctx context.Context, s *db.CoreStore) (map[string]Counts, *DueAction, []DueAction, error) {
	byKind, err := CountsByKind(ctx, s)
	if err != nil {
		return nil, nil, nil, err
	}
	soon, err := Soonest(ctx, s)
	if err != nil {
		return nil, nil, nil, err
	}
	items, err := FailingSample(ctx, s, sample)
	return byKind, soon, items, err
}
