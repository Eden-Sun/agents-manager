package voice

import (
	"context"
	"database/sql"
	"errors"
)

type SQLStore struct{ DB *sql.DB }

func (s SQLStore) Insert(ctx context.Context, id string, fp Fingerprint) (bool, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO voice_transcription_requests (request_id, fingerprint) VALUES (?, ?) ON CONFLICT (request_id) DO NOTHING", id, fp[:])
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s SQLStore) Complete(ctx context.Context, id string, fp Fingerprint) (int64, error) {
	res, err := s.DB.ExecContext(ctx, "UPDATE voice_transcription_requests SET completed=1 WHERE request_id=? AND fingerprint=? AND completed=0", id, fp[:])
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s SQLStore) Lookup(ctx context.Context, id string) ([]byte, bool, bool, error) {
	var fp []byte
	var completed bool
	err := s.DB.QueryRowContext(ctx, "SELECT fingerprint, completed FROM voice_transcription_requests WHERE request_id=?", id).Scan(&fp, &completed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	return fp, completed, true, nil
}
