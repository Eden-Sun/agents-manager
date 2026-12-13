package promote

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func CheckpointSession(ctx context.Context, s *db.CoreStore, runID string, l Located) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE runs SET native_session_id = ?, transcript_path = ? WHERE id = ? AND (native_session_id IS NULL OR native_session_id = '')", l.SessionID, l.Src, runID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n > 0 {
			return nil
		}
		rows, err := q.QueryContext(ctx, "SELECT native_session_id, transcript_path FROM runs WHERE id = ?", runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return errors.New("run 不見了")
		}
		var sid, path sql.NullString
		if err := rows.Scan(db.StrictDests(&sid, &path)...); err != nil {
			return err
		}
		if sid.Valid && path.Valid && sid.String == l.SessionID {
			if st, err := os.Stat(path.String); err == nil && st.Mode().IsRegular() {
				return nil
			}
		}
		return errors.New("child 的 run 上沒有可用的 session 記錄")
	})
}

func LocateRecorded(ctx context.Context, s *db.CoreStore, botID string) (Located, error) {
	var runID string
	var sid, path sql.NullString
	found := false
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, RecordedSessionSQL, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&runID, &sid, &path)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return Located{}, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	if !found || !path.Valid {
		return PickRecorded("", nil)
	}
	located, err := PickRecorded(sid.String, &path.String)
	if err == nil {
		located.RecordedRunID = runID
	}
	return located, err
}
