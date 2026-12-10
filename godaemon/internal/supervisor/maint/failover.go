package maint

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const ReassignAfterSecs int64 = 300

const (
	reassignableKind      = "approval_requested"
	approvalMaxAgeSecs    = 24 * 60 * 60
	ownerExpr             = "COALESCE(claimed_by, role)"
	defaultOwner          = "patrol"
	sqlOpenApprovalEvents = "SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND kind=? AND state!='handled' ORDER BY created_at ASC, rowid ASC"
	sqlApprovalByID       = "SELECT * FROM supervisor_approvals WHERE id=?"
	sqlCloseSettledEvent  = "UPDATE supervisor_inbox SET state='handled', acked_by='daemon', updated_at=? WHERE id=? AND state!='handled'"
	sqlReassignOne        = "UPDATE supervisor_inbox SET role='patrol', claimed_by=NULL, wake=1, state='pending', payload_json=?, notify_attempts=0, notify_next_at=NULL, notify_turn_id=NULL, notify_delivery=NULL, notify_error=NULL, delivered_at=NULL, updated_at=? WHERE id=? AND {owner}='responder' AND state!='handled'"
)

type Emit func(event string, payload map[string]any)

type inboxEvent struct {
	ID          string
	CreatedAt   string
	PayloadJSON string
	ClaimedBy   *string
	Role        *string
}

func ResponderUnavailable(ctx context.Context, s *db.CoreStore, fault func(store.Role) *string) string {
	state := health.ReadRoleState(ctx, s, store.RoleResponder, fault)
	if !state.IsUnavailable() {
		return ""
	}
	reason, _ := state.UnavailableReason()
	return reason
}

func ShouldReassign(ageSecs int64, owner, unavailable string) bool {
	return unavailable != "" && owner == store.RoleResponder.AsStr() && ageSecs >= ReassignAfterSecs
}

func ReassignStaleApprovals(ctx context.Context, s *db.CoreStore, unavailable string, emit Emit) (int, error) {
	now := db.Now()
	var rows []map[string]any
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, err = queryMaps(ctx, q, sqlOpenApprovalEvents, store.SupervisorID, reassignableKind)
		return err
	}); err != nil {
		return 0, err
	}
	moved := 0
	for _, row := range rows {
		e := inboxEventOf(row)
		settled, err := approvalNeedsNoDecision(ctx, s, e, now)
		if err != nil {
			slog.Warn("could not read the approval behind an inbox event", "event", e.ID, "error", err)
			continue
		}
		if settled {
			closeSettledEvent(ctx, s, e.ID, now)
			continue
		}
		if unavailable == "" {
			continue
		}
		owner := ownerOrDefault(e.ClaimedBy, e.Role)
		if !ShouldReassign(ageSecs(e.CreatedAt, nowTime(now)), owner, unavailable) {
			continue
		}
		ok, err := reassignOne(ctx, s, e, unavailable, now)
		switch {
		case err != nil:
			slog.Warn("could not reassign an approval", "event", e.ID, "error", err)
		case ok:
			moved++
			slog.Warn("approval reassigned to patrol: the responder is unavailable", "event", e.ID, "reason", unavailable)
		}
	}
	if moved > 0 && unavailable != "" && emit != nil {
		emit("supervisor_changed", map[string]any{"approvals_reassigned": moved, "to_role": store.RolePatrol.AsStr(), "reason": unavailable})
	}
	return moved, nil
}

func nowTime(now string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05.000Z", now)
	if err != nil {
		return time.Now()
	}
	return t
}

func closeSettledEvent(ctx context.Context, s *db.CoreStore, id, now string) {
	err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlCloseSettledEvent, now, id)
		return err
	})
	if err != nil {
		slog.Warn("could not close the inbox event of a settled approval", "event", id, "error", err)
		return
	}
	slog.Info("approval no longer pending or already expired; closed its inbox event instead of reassigning", "event", id)
}

func approvalNeedsNoDecision(ctx context.Context, s *db.CoreStore, e inboxEvent, now string) (bool, error) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(e.PayloadJSON), &payload); err != nil || payload == nil {
		payload = map[string]any{}
	}
	id, ok := payloadID(payload)
	if !ok {
		return false, nil
	}
	var rows []map[string]any
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, err = queryMaps(ctx, q, sqlApprovalByID, id)
		return err
	}); err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return false, nil
	}
	status := stringOf(rows[0]["status"])
	if status != "pending" {
		return true, nil
	}
	expiry, ok := effectiveExpiry(nullableString(rows[0]["expires_at"]), nullableString(rows[0]["decided_at"]))
	return ok && cmpTS(expiry, now) <= 0, nil
}

func payloadID(payload map[string]any) (string, bool) {
	for _, key := range []string{"approval_id", "id"} {
		if v, present := payload[key]; present {
			id, _ := v.(string)
			return id, id != ""
		}
	}
	return "", false
}

func effectiveExpiry(expiresAt, decidedAt *string) (string, bool) {
	if expiresAt != nil {
		return *expiresAt, true
	}
	if decidedAt == nil {
		return "", false
	}
	decided, ok := rstime.ParseRFC3339(*decidedAt)
	if !ok {
		return "", false
	}
	return decided.Instant.Add(approvalMaxAgeSecs * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), true
}

func reassignOne(ctx context.Context, s *db.CoreStore, e inboxEvent, reason, now string) (bool, error) {
	var payload any
	if err := json.Unmarshal([]byte(e.PayloadJSON), &payload); err != nil {
		payload = map[string]any{}
	}
	if m, ok := payload.(map[string]any); ok {
		m["reassigned_from"] = store.RoleResponder.AsStr()
		m["reassigned_reason"] = reason
		m["reassigned_at"] = now
		m["to_role"] = store.RolePatrol.AsStr()
	}
	body, err := serdejson.MarshalSortedString(payload)
	if err != nil {
		return false, err
	}
	stmt := strings.ReplaceAll(sqlReassignOne, "{owner}", ownerExpr)
	var n int64
	err = s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, stmt, body, now, e.ID)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

func ownerOrDefault(claimedBy, role *string) string {
	if claimedBy != nil {
		return *claimedBy
	}
	if role != nil {
		return *role
	}
	return defaultOwner
}

func ageSecs(iso string, now time.Time) int64 {
	t, ok := rstime.ParseRFC3339(iso)
	if !ok {
		return 0
	}
	return int64(now.Sub(t.Instant) / time.Second)
}

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func inboxEventOf(row map[string]any) inboxEvent {
	return inboxEvent{
		ID:          stringOf(row["id"]),
		CreatedAt:   stringOf(row["created_at"]),
		PayloadJSON: stringOf(row["payload_json"]),
		ClaimedBy:   nullableString(row["claimed_by"]),
		Role:        nullableString(row["role"]),
	}
}

func queryMaps(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]map[string]any, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
			} else {
				m[c] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func nullableString(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}
