package releasetriagecheck

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type fileStore struct{ conn *sql.DB }

func (s fileStore) Read(fn func(q db.CoreConn) error) error { return fn(s.conn) }

func (s fileStore) Write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return db.WithWriteTx(ctx, s.conn, func(tx *sql.Tx) error { return fn(tx) })
}

type fileLedger struct {
	conn  *sql.DB
	store fileStore
}

func openFileLedger(path string) (Ledger, error) {
	conn, err := db.OpenRWFile(path)
	if err != nil {
		return nil, err
	}
	return fileLedger{conn: conn, store: fileStore{conn: conn}}, nil
}

func (l fileLedger) MaxVersion(kind string) (string, bool, error) {
	v, err := triageledger.MaxVersion(context.Background(), l.store, kind)
	if err != nil || v == nil {
		return "", false, err
	}
	return *v, true, nil
}

func (l fileLedger) InsertBaseline(kind, version string) error {
	return triageledger.InsertBaseline(context.Background(), l.store, kind, version)
}

func (l fileLedger) InsertVersion(kind, version string, entries []Entry) error {
	_, err := triageledger.InsertVersion(context.Background(), l.store, kind, version, entries)
	return err
}

func (l fileLedger) RowsWithStatus(kind string, status Status) ([]Row, error) {
	rows, err := triageledger.RowsWithStatus(context.Background(), l.store, kind, string(status))
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row{
			Kind:         r.Kind,
			Version:      r.Version,
			Status:       Status(r.Status),
			Entries:      r.Entries,
			DispatchedAt: r.DispatchedAt,
			DispatchGen:  r.DispatchGen,
			Attempts:     r.Attempts,
		})
	}
	return out, nil
}

func (l fileLedger) RequeueSnapshot(row Row) (Status, bool, error) {
	next, moved, err := triageledger.RequeueSnapshot(context.Background(), l.store, triageledger.Row{
		Kind:         row.Kind,
		Version:      row.Version,
		Status:       string(row.Status),
		DispatchedAt: row.DispatchedAt,
		DispatchGen:  row.DispatchGen,
		Attempts:     row.Attempts,
	})
	return Status(next), moved, err
}

func (l fileLedger) Close() error { return l.conn.Close() }
