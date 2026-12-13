package supervisorinbox

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const claimOwnershipSQL = "SELECT json_group_array(json_object('id',b.id,'project',b.project_id,'kind',b.kind,'parent',b.parent_bot_id,'host',p.host,'run',r.id,'session',r.native_session_id,'run_host',r.host,'generation',r.host_generation)) FROM bots b JOIN projects p ON p.id=b.project_id LEFT JOIN runs r ON r.id=(SELECT id FROM runs WHERE bot_id=b.id ORDER BY rowid DESC LIMIT 1) WHERE b.id IN (SELECT value FROM json_each(?)) AND b.deleted_at IS NULL AND p.handed_off_to IS NULL ORDER BY b.id"

const botsLiveCountSQL = "SELECT COUNT(DISTINCT b.id) FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id IN (SELECT value FROM json_each(?)) AND b.deleted_at IS NULL AND p.handed_off_to IS NULL"

const insertInboxSQL = "INSERT OR IGNORE INTO supervisor_inbox (id, supervisor_id, event_key, assignment_id, bot_id, turn_id, kind, payload_json, state, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?, 'pending', ?, ?)"

const insertInboxIfLiveSQL = "INSERT OR IGNORE INTO supervisor_inbox (id, supervisor_id, event_key, assignment_id, bot_id, turn_id, kind, payload_json, state, created_at, updated_at) SELECT ?,?,?,?,?,?,?,?, 'pending', ?, ? WHERE (" + botsLiveCountSQL + ") = (SELECT COUNT(DISTINCT value) FROM json_each(?)) AND (" + claimOwnershipSQL + ") = ?"

type InboxObserver func(eventKey, kind string, payload map[string]any)

var inboxObserver atomic.Pointer[InboxObserver]

func SetInboxObserver(f InboxObserver) {
	if f == nil {
		return
	}
	inboxObserver.CompareAndSwap(nil, &f)
}

func observeNew(eventKey, kind string, payload map[string]any) {
	if f := inboxObserver.Load(); f != nil {
		(*f)(eventKey, kind, payload)
	}
}

func AssignmentByID(ctx context.Context, q db.CoreConn, id string) (*Assignment, error) {
	return firstAssignment(ctx, q, "SELECT "+AssignmentColumns+" FROM supervisor_assignments WHERE id=?", id)
}

func AssignmentByCRID(ctx context.Context, q db.CoreConn, crid string) (*Assignment, error) {
	return firstAssignment(ctx, q, "SELECT "+AssignmentColumns+" FROM supervisor_assignments WHERE supervisor_id=? AND client_request_id=?", SupervisorID, crid)
}

func AssignmentByTurn(ctx context.Context, q db.CoreConn, turnID string) (*Assignment, error) {
	return firstAssignment(ctx, q, "SELECT "+AssignmentColumns+" FROM supervisor_assignments WHERE turn_id=? LIMIT 1", turnID)
}

func UnsettledAssignments(ctx context.Context, q db.CoreConn) ([]Assignment, error) {
	return queryAssignments(ctx, q, "SELECT "+AssignmentColumns+" FROM supervisor_assignments WHERE supervisor_id=? AND status IN ("+SQLList(OpenStates)+") ORDER BY created_at ASC, rowid ASC", SupervisorID)
}

func firstAssignment(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*Assignment, error) {
	list, err := queryAssignments(ctx, q, stmt, args...)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func queryAssignments(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]Assignment, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("query supervisor_assignments：%w", err)
	}
	defer rows.Close()
	var out []Assignment
	for rows.Next() {
		a, err := ScanAssignment(rows)
		if err != nil {
			return nil, fmt.Errorf("query supervisor_assignments：%w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query supervisor_assignments：%w", err)
	}
	return out, nil
}

func PushInboxTx(ctx context.Context, q db.CoreConn, eventKey, kind string, assignmentID, botID, turnID *string, payload map[string]any) (string, bool, error) {
	body, err := serdejson.MarshalSorted(payload)
	if err != nil {
		return "", false, fmt.Errorf("encode inbox payload：%w", err)
	}
	id, now := db.NewULID(), db.Now()
	res, err := q.ExecContext(ctx, insertInboxSQL, id, SupervisorID, eventKey, nullable(assignmentID), nullable(botID), nullable(turnID), kind, string(body), now, now)
	if err != nil {
		return "", false, fmt.Errorf("insert supervisor_inbox：%w", err)
	}
	return idIfInserted(res, id)
}

func PushInbox(ctx context.Context, s *db.CoreStore, eventKey, kind string, assignmentID, botID, turnID *string, payload map[string]any) (string, bool, error) {
	var id string
	var inserted bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		id, inserted, err = PushInboxTx(ctx, q, eventKey, kind, assignmentID, botID, turnID, payload)
		return err
	})
	if err != nil {
		return "", false, err
	}
	if inserted {
		observeNew(eventKey, kind, payload)
	}
	return id, inserted, nil
}

func BotsLive(ctx context.Context, q db.CoreConn, ids []string) (bool, error) {
	idJSON, err := idsJSON(ids)
	if err != nil {
		return false, err
	}
	alive, err := scalarInt(ctx, q, botsLiveCountSQL, idJSON)
	if err != nil {
		return false, fmt.Errorf("count bots：%w", err)
	}
	want, err := scalarInt(ctx, q, "SELECT COUNT(DISTINCT value) FROM json_each(?)", idJSON)
	if err != nil {
		return false, fmt.Errorf("count bot ids：%w", err)
	}
	return alive == want, nil
}

func ClaimOwnership(ctx context.Context, q db.CoreConn, ids []string) (string, error) {
	idJSON, err := idsJSON(ids)
	if err != nil {
		return "", err
	}
	out, err := scalarString(ctx, q, claimOwnershipSQL, idJSON)
	if err != nil {
		return "", fmt.Errorf("claim ownership：%w", err)
	}
	return out, nil
}

func scalarInt(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	var n int64
	err := scanFirst(ctx, q, stmt, args, &n)
	return n, err
}

func scalarString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (string, error) {
	var s string
	err := scanFirst(ctx, q, stmt, args, &s)
	return s, err
}

func scanFirst(ctx context.Context, q db.CoreConn, stmt string, args []any, dests ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return fmt.Errorf("no row")
	}
	if err := rows.Scan(db.StrictDests(dests...)...); err != nil {
		return err
	}
	return rows.Err()
}

func PushInboxIfLiveTx(ctx context.Context, q db.CoreConn, eventKey, kind string, assignmentID, botID, turnID *string, payload map[string]any, liveBots []string, ownership string) (string, bool, error) {
	body, err := serdejson.MarshalSorted(payload)
	if err != nil {
		return "", false, fmt.Errorf("encode inbox payload：%w", err)
	}
	live, err := idsJSON(liveBots)
	if err != nil {
		return "", false, err
	}
	id, now := db.NewULID(), db.Now()
	res, err := q.ExecContext(ctx, insertInboxIfLiveSQL,
		id, SupervisorID, eventKey, nullable(assignmentID), nullable(botID), nullable(turnID), kind, string(body), now, now,
		live, live, live, ownership)
	if err != nil {
		return "", false, fmt.Errorf("insert supervisor_inbox：%w", err)
	}
	return idIfInserted(res, id)
}

func PushInboxIfLive(ctx context.Context, s *db.CoreStore, eventKey, kind string, assignmentID, botID, turnID *string, payload map[string]any, liveBots []string, ownership string) (string, bool, error) {
	var id string
	var inserted bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		id, inserted, err = PushInboxIfLiveTx(ctx, q, eventKey, kind, assignmentID, botID, turnID, payload, liveBots, ownership)
		return err
	})
	if err != nil {
		return "", false, err
	}
	if inserted {
		observeNew(eventKey, kind, payload)
	}
	return id, inserted, nil
}

func PushOpsAlert(ctx context.Context, s *db.CoreStore, key string, botID *string, payload map[string]any) (string, bool, error) {
	return PushInbox(ctx, s, key, "ops_alert", nil, botID, nil, payload)
}

func OpsAlertPayload(reason, subject string, extra map[string]any, detail, action any) map[string]any {
	m := make(map[string]any, len(extra)+5)
	for k, v := range extra {
		m[k] = v
	}
	m["source"] = "daemon"
	m["reason"] = reason
	m["subject"] = subject
	m["detail"] = detail
	m["action"] = action
	return m
}

func AddNoteTx(ctx context.Context, q db.CoreConn, kind string, body any) (string, error) {
	raw, err := serdejson.MarshalSorted(body)
	if err != nil {
		return "", fmt.Errorf("encode note body：%w", err)
	}
	id := db.NewULID()
	if _, err := q.ExecContext(ctx, "INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)", id, SupervisorID, kind, string(raw), db.Now()); err != nil {
		return "", fmt.Errorf("insert supervisor_notes：%w", err)
	}
	return id, nil
}

func AddNote(ctx context.Context, s *db.CoreStore, kind string, body any) (string, error) {
	var id string
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		id, err = AddNoteTx(ctx, q, kind, body)
		return err
	})
	return id, err
}

func idsJSON(ids []string) (string, error) {
	if ids == nil {
		ids = []string{}
	}
	return serdejson.MarshalString(ids)
}

func nullable(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func idIfInserted(res interface{ RowsAffected() (int64, error) }, id string) (string, bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, fmt.Errorf("supervisor_inbox rows affected：%w", err)
	}
	if n == 0 {
		return "", false, nil
	}
	return id, true, nil
}
