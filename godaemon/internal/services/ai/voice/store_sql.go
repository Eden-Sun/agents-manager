package voice

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	insertRequestSQL   = "INSERT INTO voice_transcription_requests (request_id, fingerprint) VALUES (?, ?) ON CONFLICT (request_id) DO NOTHING"
	completeRequestSQL = "UPDATE voice_transcription_requests SET completed=1 WHERE request_id=? AND fingerprint=? AND completed=0"
	lookupRequestSQL   = "SELECT fingerprint, completed FROM voice_transcription_requests WHERE request_id=?"
	subjectBotSQL      = "SELECT name, project_id FROM bots WHERE id=? AND deleted_at IS NULL"
	subjectProjectSQL  = "SELECT label FROM projects WHERE id=? AND deleted_at IS NULL"
)

type SQLStore struct{ DB *db.CoreStore }

func (s SQLStore) exec(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := s.DB.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (s SQLStore) row(ctx context.Context, query, arg string, dest ...any) (bool, error) {
	found := false
	err := s.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, arg)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			found = true
		}
		return rows.Err()
	})
	return found, err
}

func (s SQLStore) Insert(ctx context.Context, id string, fp Fingerprint) (bool, error) {
	n, err := s.exec(ctx, insertRequestSQL, id, fp[:])
	return n == 1, err
}

func (s SQLStore) Complete(ctx context.Context, id string, fp Fingerprint) (int64, error) {
	return s.exec(ctx, completeRequestSQL, id, fp[:])
}

func (s SQLStore) Lookup(ctx context.Context, id string) ([]byte, bool, bool, error) {
	var fp []byte
	var completed bool
	found, err := s.row(ctx, lookupRequestSQL, id, &fp, &completed)
	return fp, completed, found, err
}

func (s SQLStore) Subject(ctx context.Context, botID string) (name, label string, found bool, err error) {
	var projectID string
	if found, err = s.row(ctx, subjectBotSQL, botID, db.StrictDests(&name, &projectID)...); err != nil || !found {
		return "", "", false, err
	}
	found, err = s.row(ctx, subjectProjectSQL, projectID, db.StrictDests(&label)...)
	return name, label, found, err
}
