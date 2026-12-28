package stateview

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const liveProjectsSQL = "SELECT * FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"

const queuedTurnsSQL = `SELECT t.*, c.bot_id AS queue_bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
          WHERE t.status = 'queued' ORDER BY CASE t.queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, t.created_at, t.id`

const marksSQL = `SELECT r.bot_id, r.read_at, r.message_id, m.rowid
           FROM bot_reads r
           LEFT JOIN messages m ON m.id = r.message_id AND m.created_at = r.read_at
            AND m.conversation_id IN (SELECT id FROM conversations WHERE bot_id = r.bot_id)`

const unreadSQL = `SELECT c.bot_id, COUNT(DISTINCT COALESCE(m.turn_id, 'msg:' || m.id))
           FROM conversations c
           LEFT JOIN bot_reads r ON r.bot_id = c.bot_id
           CROSS JOIN messages m INDEXED BY messages_assistant_unread
           LEFT JOIN messages read_m ON read_m.id = r.message_id AND read_m.created_at = r.read_at
            AND read_m.conversation_id = c.id
          WHERE c.bot_id NOT IN (SELECT id FROM bots WHERE deleted_at IS NOT NULL) AND m.conversation_id = c.id AND m.created_at >= COALESCE(r.read_at, '') AND m.role = 'assistant'
            AND NOT EXISTS (SELECT 1 FROM turns kt WHERE kt.id = m.turn_id AND (kt.client_request_id LIKE 'keep-warm:%' OR kt.client_request_id LIKE 'keepalive:%'
                 OR ((kt.client_request_id LIKE 'child-done:%' OR kt.client_request_id LIKE 'child-blocked:%')
                     AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = kt.id AND um.role = 'user'
                                      AND um.content NOT LIKE '[daemon 自動通知，不是 bot_request]%'))))
            AND NOT (EXISTS (SELECT 1 FROM bots eb JOIN projects ep ON ep.id = eb.project_id WHERE eb.id = c.bot_id AND ep.mode = 'expert' AND COALESCE(eb.role, '') <> 'manager')
                 AND EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NOT NULL)
                 AND NOT EXISTS (SELECT 1 FROM messages um WHERE um.turn_id = m.turn_id AND um.role = 'user' AND um.relay_from IS NULL))
            AND (r.bot_id IS NULL OR m.created_at > r.read_at OR (m.created_at = r.read_at AND
                 CASE WHEN read_m.rowid IS NULL THEN m.id > r.message_id ELSE m.rowid > read_m.rowid END))
          GROUP BY c.bot_id`

const scheduledBotsSQL = "SELECT DISTINCT bot_id FROM schedules WHERE deleted_at IS NULL"

const policyRevsSQL = "SELECT bot_id, policy_rev FROM runs WHERE state IN ('starting','running','stopping') AND policy_rev IS NOT NULL"

type ReadMark struct {
	At        string
	MessageID string
	Seq       *int64
}

type rows struct {
	projects   []db.Project
	bots       []db.Bot
	unread     map[string]int64
	marks      map[string]ReadMark
	runs       map[string]db.Run
	queued     map[string]map[string]any
	userQueue  map[string][]any
	lastTurns  map[string]cacheclock.LastTurn
	scheduled  map[string]bool
	policyRevs map[string]string
}

func readRows(ctx context.Context, q db.CoreConn) (rows, error) {
	var out rows
	var err error
	if out.projects, err = LiveProjects(ctx, q); err != nil {
		return out, err
	}
	if out.bots, err = db.LiveBots(ctx, q); err != nil {
		return out, err
	}
	if out.unread, err = UnreadCounts(ctx, q); err != nil {
		return out, err
	}
	if out.marks, err = Marks(ctx, q); err != nil {
		return out, err
	}
	if out.runs, err = activeRunsByBot(ctx, q); err != nil {
		return out, err
	}
	if out.queued, out.userQueue, err = queuedTurnsByBot(ctx, q); err != nil {
		return out, err
	}
	if out.lastTurns, err = cacheclock.LastTurnsByBot(ctx, q); err != nil {
		return out, err
	}
	out.scheduled = map[string]bool{}
	if err = each(ctx, q, scheduledBotsSQL, func(r *sql.Rows) error {
		var id string
		if err := r.Scan(db.StrictDests(&id)...); err != nil {
			return err
		}
		out.scheduled[id] = true
		return nil
	}); err != nil {
		return out, err
	}
	out.policyRevs = map[string]string{}
	err = each(ctx, q, policyRevsSQL, func(r *sql.Rows) error {
		var id, rev string
		if err := r.Scan(db.StrictDests(&id, &rev)...); err != nil {
			return err
		}
		out.policyRevs[id] = rev
		return nil
	})
	return out, err
}

func each(ctx context.Context, q db.CoreConn, query string, fn func(*sql.Rows) error) error {
	r, err := q.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer r.Close()
	for r.Next() {
		if err := fn(r); err != nil {
			return err
		}
	}
	return r.Err()
}

func columnMaps(ctx context.Context, q db.CoreConn, query string) ([]map[string]any, error) {
	var out []map[string]any
	r, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cols, err := r.Columns()
	if err != nil {
		return nil, err
	}
	for r.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := r.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				vals[i] = string(b)
			}
			m[c] = vals[i]
		}
		out = append(out, m)
	}
	return out, r.Err()
}

func colStr(m map[string]any, k string) (string, error) {
	switch v := m[k].(type) {
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("column %s: want TEXT, got %T", k, m[k])
	}
}

func colOptStr(m map[string]any, k string) (*string, error) {
	if m[k] == nil {
		return nil, nil
	}
	s, err := colStr(m, k)
	return &s, err
}

func colInt(m map[string]any, k string) (int64, error) {
	switch v := m[k].(type) {
	case int64:
		return v, nil
	default:
		return 0, fmt.Errorf("column %s: want INTEGER, got %T", k, m[k])
	}
}

func colOptInt(m map[string]any, k string) (*int64, error) {
	if m[k] == nil {
		return nil, nil
	}
	n, err := colInt(m, k)
	return &n, err
}

func LiveProjects(ctx context.Context, q db.CoreConn) ([]db.Project, error) {
	ms, err := columnMaps(ctx, q, liveProjectsSQL)
	if err != nil {
		return nil, err
	}
	out := make([]db.Project, 0, len(ms))
	for _, m := range ms {
		p, err := projectOf(m)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func projectOf(m map[string]any) (db.Project, error) {
	var p db.Project
	var errs [17]error
	p.ID, errs[0] = colStr(m, "id")
	p.Path, errs[1] = colStr(m, "path")
	p.Label, errs[2] = colStr(m, "label")
	p.Host, errs[3] = colStr(m, "host")
	p.WorkspaceID, errs[4] = colOptStr(m, "workspace_id")
	p.DeletedAt, errs[5] = colOptStr(m, "deleted_at")
	p.CreatedAt, errs[6] = colStr(m, "created_at")
	p.Position, errs[7] = colInt(m, "position")
	p.HandedOffTo, errs[8] = colOptStr(m, "handed_off_to")
	p.Mode, errs[9] = colStr(m, "mode")
	p.ExecutorPoolJSON, errs[10] = colStr(m, "executor_pool_json")
	p.RolePolicyJSON, errs[11] = colStr(m, "role_policy_json")
	p.DeputyBotID, errs[12] = colOptStr(m, "deputy_bot_id")
	p.DeputyAfterSec, errs[13] = colOptInt(m, "deputy_after_sec")
	p.ExecutorGrantsJSON, errs[14] = colStr(m, "executor_grants_json")
	p.SpecialistDispatch, errs[15] = colInt(m, "specialist_dispatch")
	p.WorkMode, errs[16] = colInt(m, "work_mode")
	for _, e := range errs {
		if e != nil {
			return p, e
		}
	}
	return p, nil
}

func activeRunsByBot(ctx context.Context, q db.CoreConn) (map[string]db.Run, error) {
	runs, err := db.AllActiveRuns(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make(map[string]db.Run, len(runs))
	for _, r := range runs {
		if _, seen := out[r.BotID]; !seen {
			out[r.BotID] = r
		}
	}
	return out, nil
}

var turnTextFields = []string{"id", "conversation_id", "origin", "status", "delivery", "created_at"}
var turnOptTextFields = []string{"run_id", "client_request_id", "native_session_id", "native_turn_id", "completed_at", "start_error", "queue_class"}
var turnIntFields = []string{"delivery_verified", "auto_resend", "awaits_start", "awaits_idle"}

func turnJSON(m map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(turnTextFields)+len(turnOptTextFields)+len(turnIntFields))
	for _, k := range turnTextFields {
		v, err := colStr(m, k)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	for _, k := range turnOptTextFields {
		v, err := colOptStr(m, k)
		if err != nil {
			return nil, err
		}
		if v == nil {
			out[k] = nil
		} else {
			out[k] = *v
		}
	}
	for _, k := range turnIntFields {
		v, err := colInt(m, k)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func queuedTurnsByBot(ctx context.Context, q db.CoreConn) (map[string]map[string]any, map[string][]any, error) {
	ms, err := columnMaps(ctx, q, queuedTurnsSQL)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]map[string]any{}
	userQueue := map[string][]any{}
	for _, m := range ms {
		bot, err := colStr(m, "queue_bot_id")
		if err != nil {
			return nil, nil, err
		}
		class, err := colStr(m, "queue_class")
		if err != nil {
			return nil, nil, err
		}
		_, seen := out[bot]
		users := class == string(ports.QueueClassUser)
		if seen && !users {
			continue
		}
		t, err := turnJSON(m)
		if err != nil {
			return nil, nil, err
		}
		if !seen {
			out[bot] = t
		}
		if users {
			userQueue[bot] = append(userQueue[bot], t)
		}
	}
	return out, userQueue, nil
}

func UnreadCounts(ctx context.Context, q db.CoreConn) (map[string]int64, error) {
	out := map[string]int64{}
	err := each(ctx, q, unreadSQL, func(r *sql.Rows) error {
		var id string
		var n int64
		if err := r.Scan(db.StrictDests(&id, &n)...); err != nil {
			return err
		}
		out[id] = n
		return nil
	})
	return out, err
}

func Marks(ctx context.Context, q db.CoreConn) (map[string]ReadMark, error) {
	out := map[string]ReadMark{}
	err := each(ctx, q, marksSQL, func(r *sql.Rows) error {
		var id string
		var m ReadMark
		if err := r.Scan(db.StrictDests(&id, &m.At, &m.MessageID, &m.Seq)...); err != nil {
			return err
		}
		out[id] = m
		return nil
	})
	return out, err
}

func MarkJSON(m ReadMark) map[string]any {
	out := map[string]any{"at": m.At, "id": m.MessageID}
	if m.Seq != nil {
		out["seq"] = *m.Seq
	}
	return out
}
