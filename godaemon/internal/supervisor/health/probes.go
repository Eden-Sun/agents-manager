package health

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	ownerExpr                    = "COALESCE(claimed_by, role)"
	exhaustedScanMax             = 20
	responderUndeliveredAttempts = 5
)

type probeAssignment struct {
	ID            string
	TargetBotID   *string
	Status        string
	UpdatedAt     string
	Attempts      int64
	Error         *string
	NextAttemptAt *string
	CreatedAt     string
}

type probeInbox struct {
	ID             string
	Kind           string
	EventKey       string
	CreatedAt      string
	NotifyAttempts int64
	NotifyError    *string
}

type stalledApproval struct {
	ID        string
	WaitSecs  int64
	Requester string
}

const assignmentProbeColumns = "id, target_bot_id, status, updated_at, attempts, error, next_attempt_at, created_at"

func scanAssignments(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]probeAssignment, error) {
	r, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []probeAssignment
	for r.Next() {
		var a probeAssignment
		if err := r.Scan(db.StrictDests(&a.ID, &a.TargetBotID, &a.Status, &a.UpdatedAt, &a.Attempts, &a.Error, &a.NextAttemptAt, &a.CreatedAt)...); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, r.Err()
}

func scanInbox(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]probeInbox, error) {
	r, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []probeInbox
	for r.Next() {
		var e probeInbox
		if err := r.Scan(db.StrictDests(&e.ID, &e.Kind, &e.EventKey, &e.CreatedAt, &e.NotifyAttempts, &e.NotifyError)...); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, r.Err()
}

func stalledStatesSQL() string {
	return supervisorinbox.SQLList(supervisorinbox.StalledStates)
}

func openStatesSQL() string {
	return supervisorinbox.SQLList(supervisorinbox.OpenStates)
}

const (
	sqlAssignmentsIdleSince   = "SELECT %s FROM supervisor_assignments WHERE supervisor_id=? AND status IN (%s) AND NOT (expects_review=0 AND status='awaiting_review') AND updated_at <= ? ORDER BY updated_at ASC"
	sqlAssignmentsUndelivered = "SELECT %s FROM supervisor_assignments WHERE supervisor_id=? AND status='queued' AND turn_id IS NULL AND created_at <= ? ORDER BY created_at ASC"
)

func assignmentsIdleSince(ctx context.Context, q db.CoreConn, cutoff string) ([]probeAssignment, error) {
	return scanAssignments(ctx, q, fmt.Sprintf(sqlAssignmentsIdleSince, assignmentProbeColumns, stalledStatesSQL()), store.SupervisorID, cutoff)
}

func assignmentsUndeliveredSince(ctx context.Context, q db.CoreConn, cutoff string) ([]probeAssignment, error) {
	return scanAssignments(ctx, q, fmt.Sprintf(sqlAssignmentsUndelivered, assignmentProbeColumns), store.SupervisorID, cutoff)
}

const (
	inboxProbeColumns       = "id, kind, event_key, created_at, notify_attempts, notify_error"
	sqlInboxOwnedBy         = "state='pending' AND notify_attempts >= ? AND COALESCE(%s, '%s')='%s'"
	sqlResponderUndelivered = "SELECT %s FROM supervisor_inbox WHERE supervisor_id=? AND state='pending' AND notify_attempts >= ? AND %s='responder' ORDER BY created_at ASC, rowid ASC"
)

type exhaustedInbox struct {
	Events []probeInbox
	Total  int64
}

func exhaustedInboxProbe(ctx context.Context, q db.CoreConn, maxAttempts int64) (exhaustedInbox, error) {
	owned := fmt.Sprintf(sqlInboxOwnedBy, ownerExpr, store.RolePatrol.AsStr(), store.RolePatrol.AsStr())
	var total int64
	total, err := scalarInt(ctx, q, "SELECT COUNT(*) FROM supervisor_inbox WHERE supervisor_id=? AND "+owned, store.SupervisorID, maxAttempts)
	if err != nil {
		return exhaustedInbox{}, err
	}
	events, err := scanInbox(ctx, q, "SELECT "+inboxProbeColumns+" FROM supervisor_inbox WHERE supervisor_id=? AND "+owned+
		" ORDER BY created_at ASC, rowid ASC LIMIT ?", store.SupervisorID, maxAttempts, exhaustedScanMax)
	if err != nil {
		return exhaustedInbox{}, err
	}
	return exhaustedInbox{Events: events, Total: total}, nil
}

func responderUndeliveredProbe(ctx context.Context, q db.CoreConn, minAttempts int64) ([]probeInbox, error) {
	return scanInbox(ctx, q, fmt.Sprintf(sqlResponderUndelivered, inboxProbeColumns, ownerExpr), store.SupervisorID, minAttempts)
}

func stalledApprovalsProbe(ctx context.Context, q db.CoreConn, afterSecs int64, now time.Time) ([]stalledApproval, error) {
	r, err := q.QueryContext(ctx, "SELECT id, created_at, wait_since, requester, expires_at FROM supervisor_approvals WHERE supervisor_id=? AND status='pending'", store.SupervisorID)
	if err != nil {
		return nil, err
	}
	type raw struct {
		id, createdAt, requester string
		waitSince, expiresAt     *string
	}
	var rows []raw
	for r.Next() {
		var x raw
		if err := r.Scan(db.StrictDests(&x.id, &x.createdAt, &x.waitSince, &x.requester, &x.expiresAt)...); err != nil {
			r.Close()
			return nil, err
		}
		rows = append(rows, x)
	}
	if err := r.Err(); err != nil {
		r.Close()
		return nil, err
	}
	r.Close()
	var out []stalledApproval
	for _, x := range rows {
		if x.expiresAt != nil {
			if exp, ok := rstime.ParseRFC3339(*x.expiresAt); ok && exp.Compare(rstime.Time{Instant: now}) <= 0 {
				continue
			}
		}
		since := x.createdAt
		if x.waitSince != nil {
			since = *x.waitSince
		}
		age := ageSecs(since, now)
		if age >= afterSecs {
			out = append(out, stalledApproval{ID: x.id, WaitSecs: age, Requester: x.requester})
		}
	}
	return out, nil
}

func ageSecs(iso string, now time.Time) int64 {
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return 0
	}
	return int64(now.Sub(t) / time.Second)
}

type liveAutostartBot struct {
	ID   string
	Name string
}

func autostartBots(ctx context.Context, q db.CoreConn) ([]liveAutostartBot, error) {
	r, err := q.QueryContext(ctx, "SELECT id, name FROM bots WHERE deleted_at IS NULL AND autostart != 0 ORDER BY position, created_at")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []liveAutostartBot
	for r.Next() {
		var b liveAutostartBot
		if err := r.Scan(db.StrictDests(&b.ID, &b.Name)...); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, r.Err()
}

func lastRunState(ctx context.Context, q db.CoreConn, botID string) (*string, error) {
	r, err := q.QueryContext(ctx, "SELECT state FROM runs WHERE bot_id=? ORDER BY started_at DESC, rowid DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if !r.Next() {
		return nil, r.Err()
	}
	var state sql.NullString
	if err := r.Scan(db.StrictDests(&state)...); err != nil {
		return nil, err
	}
	if !state.Valid {
		return nil, nil
	}
	return &state.String, nil
}

type SnapshotCounts struct {
	PendingAssignments int64
	AwaitingReview     int64
	InboxOpen          int64
}

func scalarInt(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	r, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var n int64
	if r.Next() {
		if err := r.Scan(db.StrictDests(&n)...); err != nil {
			return 0, err
		}
	}
	return n, r.Err()
}

func LoadSnapshotCounts(ctx context.Context, s *db.CoreStore) (SnapshotCounts, error) {
	var c SnapshotCounts
	err := s.Read(func(q db.CoreConn) error {
		var err error
		if c.PendingAssignments, err = scalarInt(ctx, q, "SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=? AND status IN ("+openStatesSQL()+")", store.SupervisorID); err != nil {
			return err
		}
		if c.AwaitingReview, err = scalarInt(ctx, q, "SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=? AND status='awaiting_review'", store.SupervisorID); err != nil {
			return err
		}
		c.InboxOpen, err = scalarInt(ctx, q, "SELECT COUNT(*) FROM supervisor_inbox WHERE supervisor_id=? AND state!='handled'", store.SupervisorID)
		return err
	})
	return c, err
}
