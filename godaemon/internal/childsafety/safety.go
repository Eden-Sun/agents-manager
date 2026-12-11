package childsafety

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const RestoreGraceSecs int64 = 10 * 60

const insertNoteSQL = "INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)"

func noteOn(ctx context.Context, q db.CoreConn, botID, kind, body string) error {
	_, err := q.ExecContext(ctx, insertNoteSQL, db.NewULID(), botID, kind, body, db.Now())
	return err
}

func note(ctx context.Context, s *db.CoreStore, botID, kind, body string) error {
	return s.Write(ctx, func(q db.CoreConn) error { return noteOn(ctx, q, botID, kind, body) })
}

func HoldAfterNameTaken(ctx context.Context, s *db.CoreStore, botID, agent string) error {
	return note(ctx, s, botID, "child_retirement_hold", "agent_name_taken: herdr refused to start `"+agent+"`; ownership is uncertain")
}

func ClearAfterSuccessfulRestart(ctx context.Context, s *db.CoreStore, botID string) error {
	return note(ctx, s, botID, "child_retirement_hold", "cleared: a later in-pane restart succeeded")
}

func RecordRetirementGrace(ctx context.Context, s *db.CoreStore, botID string) (string, error) {
	var until string
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		until, err = RecordRetirementGraceOn(ctx, q, botID)
		return err
	})
	return until, err
}

func RecordRetirementGraceOn(ctx context.Context, q db.CoreConn, botID string) (string, error) {
	until := db.IsoIn(RestoreGraceSecs)
	if err := noteOn(ctx, q, botID, "child_retirement_grace", until); err != nil {
		return "", err
	}
	return until, nil
}

func ClearRetirementGrace(ctx context.Context, s *db.CoreStore, botID string) error {
	return note(ctx, s, botID, "child_retirement_grace", db.Now())
}

func RetirementBlock(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = RetirementBlockOn(ctx, q, botID)
		return err
	})
	return out, err
}

func latest(ctx context.Context, q db.CoreConn, sqlText, botID string) (*string, error) {
	rows, err := q.QueryContext(ctx, sqlText, botID)
	if err != nil {
		return nil, err
	}
	var body sql.NullString
	found := rows.Next()
	if found {
		err = rows.Scan(&body)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil || !found {
		return nil, err
	}
	return &body.String, nil
}

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func RetirementBlockOn(ctx context.Context, q db.CoreConn, botID string) (*string, error) {
	hold, err := latest(ctx, q, "SELECT body FROM supervisor_notes WHERE supervisor_id=? AND kind='child_retirement_hold' ORDER BY created_at DESC, rowid DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	if hold != nil && !strings.HasPrefix(*hold, "cleared:") {
		return hold, nil
	}
	grace, err := latest(ctx, q, "SELECT body FROM supervisor_notes WHERE supervisor_id=? AND kind='child_retirement_grace' ORDER BY created_at DESC, rowid DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	if grace != nil && cmpTS(*grace, db.Now()) > 0 {
		reason := "child retirement grace period ends at " + *grace
		return &reason, nil
	}
	return nil, nil
}
