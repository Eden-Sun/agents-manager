package store

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	inboxSQL = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? ORDER BY created_at DESC LIMIT ?`

	openInboxSQL = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state!='handled' ORDER BY created_at ASC, id ASC LIMIT ?`

	ackInboxSQL = `UPDATE supervisor_inbox SET state='handled', updated_at=? WHERE supervisor_id=? AND id=?`

	approvalsSQL = `SELECT * FROM supervisor_approvals WHERE supervisor_id=? ORDER BY created_at DESC LIMIT ?`

	leasesSQL = `SELECT * FROM supervisor_leases ORDER BY resource`

	approvalDecisionsSQL = `SELECT body, created_at FROM supervisor_notes WHERE supervisor_id=? AND kind='approval_decision' ORDER BY created_at ASC, rowid ASC`

	approvalDecisionsForSQL = `SELECT body, created_at FROM supervisor_notes WHERE supervisor_id=? AND kind='approval_decision'
           AND CASE WHEN json_valid(body) THEN json_extract(body, '$.approval_id') END IN (SELECT value FROM json_each(?))
         ORDER BY created_at ASC, rowid ASC`

	pruneHandledTemplate = `DELETE FROM supervisor_inbox
          WHERE supervisor_id = ? AND state = 'handled' AND kind IN ({kinds}) AND {ts} <= ?
            AND NOT (kind = 'ops_alert' AND event_key GLOB 'ops_alert:daemon:host_baseline:*')`
)

const PruneHandledAfterSecs int64 = 60 * 24 * 3600

var PrunableKinds = [3]string{"health_changed", "ops_alert", "bot_request"}

func Inbox(ctx context.Context, s *db.CoreStore, limit int64) ([]InboxRow, error) {
	return queryInbox(ctx, s, inboxSQL, SupervisorID, limit)
}

func OpenInbox(ctx context.Context, s *db.CoreStore, limit int64) ([]InboxRow, error) {
	return queryInbox(ctx, s, openInboxSQL, SupervisorID, limit)
}

func AckInbox(ctx context.Context, s *db.CoreStore, id string) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = execRows(ctx, q, ackInboxSQL, db.Now(), SupervisorID, id)
		return err
	})
	return n > 0, err
}

func PruneHandledEvents(ctx context.Context, s *db.CoreStore, olderThanSecs int64) (int64, error) {
	cutoff := db.IsoIn(-olderThanSecs)
	kinds := make([]string, len(PrunableKinds))
	for i, k := range PrunableKinds {
		kinds[i] = "'" + k + "'"
	}
	stmt := strings.NewReplacer("{kinds}", strings.Join(kinds, ","), "{ts}", tsSQL("updated_at")).Replace(pruneHandledTemplate)
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = execRows(ctx, q, stmt, SupervisorID, cutoff)
		return err
	})
	return n, err
}

func Approvals(ctx context.Context, s *db.CoreStore, limit int64) ([]Approval, error) {
	var out []Approval
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[Approval](ctx, q, approvalsSQL, SupervisorID, limit)
		return err
	})
	return out, err
}

func Leases(ctx context.Context, s *db.CoreStore) ([]Lease, error) {
	var out []Lease
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[Lease](ctx, q, leasesSQL)
		return err
	})
	return out, err
}

func ApprovalDecisions(ctx context.Context, s *db.CoreStore) (map[string][]map[string]any, error) {
	return approvalDecisionRows(ctx, s, approvalDecisionsSQL, SupervisorID)
}

func ApprovalDecisionsFor(ctx context.Context, s *db.CoreStore, ids []string) (map[string][]map[string]any, error) {
	if len(ids) == 0 {
		return map[string][]map[string]any{}, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return approvalDecisionRows(ctx, s, approvalDecisionsForSQL, SupervisorID, string(b))
}

func approvalDecisionRows(ctx context.Context, s *db.CoreStore, stmt string, args ...any) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var body, at string
			if err := rows.Scan(db.StrictDests(&body, &at)...); err != nil {
				return err
			}
			var v map[string]any
			dec := json.NewDecoder(bytes.NewReader([]byte(body)))
			dec.UseNumber()
			if dec.Decode(&v) != nil || dec.More() || v == nil {
				continue
			}
			id, ok := v["approval_id"].(string)
			if !ok {
				continue
			}
			v["at"] = at
			out[id] = append(out[id], v)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
