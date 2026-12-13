package assignmentstate

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var Terminal = []string{"completed", "failed", "cancelled", "superseded"}

var InFlight = []string{"queued", "delivered", "unknown"}

var All = []string{
	"queued",
	"delivered",
	"unknown",
	"awaiting_review",
	"blocked",
	"quota_blocked",
	"completed",
	"failed",
	"cancelled",
	"superseded",
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func IsTerminal(status string) bool {
	return contains(Terminal, status)
}

func isDecision(status string) bool {
	return IsTerminal(status) || status == "blocked"
}

func Allowed(from, to string) bool {
	if IsTerminal(from) {
		return false
	}
	if isDecision(to) {
		return true
	}
	switch {
	case (to == "delivered" || to == "unknown") && contains(InFlight, from):
		return true
	case to == "awaiting_review" && contains(InFlight, from):
		return true
	case to == "quota_blocked" && contains(InFlight, from):
		return true
	case from == "quota_blocked" && to == "queued":
		return true
	}
	return false
}

func SourcesFor(to string) []string {
	var out []string
	for _, from := range All {
		if Allowed(from, to) {
			out = append(out, from)
		}
	}
	return out
}

type State string

const (
	Queued         State = "queued"
	Delivered      State = "delivered"
	Unknown        State = "unknown"
	AwaitingReview State = "awaiting_review"
	Blocked        State = "blocked"
	QuotaBlocked   State = "quota_blocked"
	Completed      State = "completed"
	Failed         State = "failed"
	Cancelled      State = "cancelled"
	Superseded     State = "superseded"
)

func Parse(s string) (State, bool) {
	if !contains(All, s) {
		return "", false
	}
	return State(s), true
}

func (s State) String() string {
	return string(s)
}

func (s State) IsTerminal() bool {
	return IsTerminal(string(s))
}

type Outcome int

const (
	Applied Outcome = iota
	Raced
	Missing
)

type Result struct {
	Outcome Outcome
	Now     string
}

const setStatusOn = `UPDATE supervisor_assignments SET status=?, updated_at=? WHERE id=? AND status=?`

const selectStatus = `SELECT status FROM supervisor_assignments WHERE id=?`

func SetStatusOn(ctx context.Context, q db.CoreConn, id string, from, to State, why string) (Result, error) {
	if from != to && !Allowed(string(from), string(to)) {
		return Result{}, fmt.Errorf("illegal assignment status transition %s -> %s (%s)", from, to, why)
	}
	res, err := q.ExecContext(ctx, setStatusOn, string(to), db.Now(), id, string(from))
	if err != nil {
		return Result{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Result{}, err
	}
	if n > 0 {
		return Result{Outcome: Applied}, nil
	}
	now, err := currentStatus(ctx, q, id)
	if err != nil {
		return Result{}, err
	}
	if now == nil {
		slog.Warn("assignment 轉移沒發生：這一筆不存在", "assignment", id, "from", from, "to", to, "why", why)
		return Result{Outcome: Missing}, nil
	}
	slog.Info("assignment 轉移沒發生：它已經不是預期的起點了", "assignment", id, "from", from, "to", to, "now", *now, "why", why)
	return Result{Outcome: Raced, Now: *now}, nil
}

func currentStatus(ctx context.Context, q db.CoreConn, id string) (*string, error) {
	rows, err := q.QueryContext(ctx, selectStatus, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var s string
	if err := rows.Scan(db.StrictDests(&s)...); err != nil {
		return nil, err
	}
	return &s, nil
}
