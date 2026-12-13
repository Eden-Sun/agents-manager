package store

import (
	"context"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type Assignment = supervisorinbox.Assignment

type StatusFilter struct {
	kind  statusFilterKind
	state string
}

type statusFilterKind int

const (
	filterAll statusFilterKind = iota
	filterOpen
	filterOne
)

var FilterAll = StatusFilter{kind: filterAll}

var FilterOpen = StatusFilter{kind: filterOpen}

func FilterOne(state string) (StatusFilter, bool) {
	for _, k := range assignmentstate.All {
		if k == state {
			return StatusFilter{kind: filterOne, state: k}, true
		}
	}
	return StatusFilter{}, false
}

func ParseStatusFilter(raw string) (StatusFilter, bool) {
	switch t := strings.TrimSpace(raw); t {
	case "":
		return FilterAll, true
	case "open":
		return FilterOpen, true
	default:
		return FilterOne(t)
	}
}

func (f StatusFilter) sql() string {
	switch f.kind {
	case filterOpen:
		return "AND status IN (" + supervisorinbox.SQLList(supervisorinbox.OpenStates) + ")"
	case filterOne:
		return "AND status = '" + f.state + "'"
	case filterAll:
		return ""
	}
	return ""
}

type Cursor struct {
	CreatedAt string
	ID        string
}

type NewAssignment struct {
	RequestID     *string
	TargetBotID   string
	ClientRequest string
	Text          string
	Ownership     []string
	FollowUpOf    *string
	ExpectsReview bool
	ReviewRole    *string
}

func InsertAssignmentLinked(ctx context.Context, s *db.CoreStore, in NewAssignment) (*Assignment, error) {
	var ownership *string
	if len(in.Ownership) > 0 {
		j, err := serdejson.MarshalString(in.Ownership)
		if err != nil {
			return nil, err
		}
		ownership = &j
	}
	now := db.Now()
	var out *Assignment
	err := s.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, insertAssignmentLinked, db.NewULID(), SupervisorID, in.RequestID, in.TargetBotID, in.ClientRequest, in.Text, ownership, in.FollowUpOf, boolInt(in.ExpectsReview), in.ReviewRole, now, now); err != nil {
			return err
		}
		a, err := supervisorinbox.AssignmentByCRID(ctx, q, in.ClientRequest)
		if err != nil {
			return err
		}
		out = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func SetTurnError(ctx context.Context, s *db.CoreStore, id, turnError string) error {
	return update(ctx, s, setTurnError, turnError, id)
}

func ListAssignmentsPage(ctx context.Context, s *db.CoreStore, before *Cursor, limit int64, f StatusFilter) ([]Assignment, error) {
	stmt := strings.Replace(listAssignmentsPage, "SELECT *", "SELECT "+supervisorinbox.AssignmentColumns, 1)
	stmt = strings.Replace(stmt, "{}", f.sql(), 1)
	var beforeCreated, beforeID *string
	if before != nil {
		beforeCreated, beforeID = &before.CreatedAt, &before.ID
	}
	return queryAssignments(ctx, s, stmt, SupervisorID, beforeCreated, beforeID, limit)
}

func ListAssignments(ctx context.Context, s *db.CoreStore, limit int64) ([]Assignment, error) {
	return ListAssignmentsPage(ctx, s, nil, limit, FilterAll)
}

func ListAssignmentsWithOpen(ctx context.Context, s *db.CoreStore, limit int64) ([]Assignment, error) {
	rows, err := ListAssignments(ctx, s, limit)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rows))
	for _, a := range rows {
		seen[a.ID] = true
	}
	unsettled, err := unsettledAssignments(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, a := range unsettled {
		if !seen[a.ID] {
			rows = append(rows, a)
		}
	}
	sortNewestFirst(rows)
	return rows, nil
}

func OpenAssignments(ctx context.Context, s *db.CoreStore) ([]Assignment, error) {
	stmt := strings.Replace(openAssignments, "SELECT *", "SELECT "+supervisorinbox.AssignmentColumns, 1)
	return queryAssignments(ctx, s, stmt, SupervisorID)
}

func unsettledAssignments(ctx context.Context, s *db.CoreStore) ([]Assignment, error) {
	var out []Assignment
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = supervisorinbox.UnsettledAssignments(ctx, q)
		return err
	})
	return out, err
}

func queryAssignments(ctx context.Context, s *db.CoreStore, stmt string, args ...any) ([]Assignment, error) {
	var out []Assignment
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := supervisorinbox.ScanAssignment(rows)
			if err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

func optionalString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var v string
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return nil, err
	}
	return &v, rows.Err()
}

func sortNewestFirst(rows []Assignment) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].CreatedAt != rows[j].CreatedAt {
			return rows[i].CreatedAt > rows[j].CreatedAt
		}
		return rows[i].ID > rows[j].ID
	})
}
