package expectreq

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ExistingSQL        = "SELECT id,prompt_text,attachments_json,state,to_turn_id FROM relay_requests WHERE from_bot_id=? AND client_request_id=? AND (to_bot_id=? OR redirected_from=? OR (cluster IS NOT NULL AND cluster=?)) ORDER BY to_bot_id<>? LIMIT 1"
	InsertSQL          = "INSERT OR IGNORE INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,track,cluster,cluster_key,origin_request_id,redirected_from,redirected_at,digest_at) SELECT ?,?,?,?,?,?,'pending',?,?,?,?,?,?,?,? WHERE ? IS NULL OR NOT EXISTS(SELECT 1 FROM relay_requests WHERE from_bot_id=? AND client_request_id=? AND cluster=?)"
	RereadSQL          = "SELECT id,prompt_text,attachments_json FROM relay_requests WHERE from_bot_id=? AND client_request_id=? AND (to_bot_id=? OR (cluster IS NOT NULL AND cluster=?)) ORDER BY id<>?, to_bot_id<>? LIMIT 1"
	StateSQL           = "SELECT state,to_turn_id FROM relay_requests WHERE id=?"
	FailSQL            = "UPDATE relay_requests SET state='failed',error=? WHERE id=? AND state='pending' AND to_turn_id IS NULL"
	FailUndeliveredSQL = "UPDATE relay_requests SET state='failed',error=? WHERE id=? AND state='pending' AND to_turn_id IS NULL AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=relay_requests.to_bot_id AND t.client_request_id=?)"
	AttachTurnSQL      = "UPDATE relay_requests SET to_turn_id=?,to_run_id=(SELECT run_id FROM turns WHERE id=?),state=CASE WHEN state='pending' AND EXISTS(SELECT 1 FROM turns WHERE id=? AND status<>'queued' AND delivery='ok' AND delivery_verified=1) THEN 'delivered' ELSE state END WHERE id=? AND state IN ('pending','delivered')"
	APIInFlightSQL     = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='in_flight')"

	reusedMessage = "client_request_id reused with different request"
	Undeliverable = "request could not be delivered"
)

type Store struct {
	DB          *db.CoreStore
	Locks       *relay.Locks
	AfterInsert func(ctx context.Context, crid string)
}

type Request struct {
	Sender, Target, CRID, Text string
	Attachments                []string
	Track, Cluster, ClusterKey *string
	RedirectedFrom             *string
}

type Existing struct {
	ID, Text, Files, State string
	Turn                   *string
}

type Created struct {
	ID       string
	Inserted bool
	State    string
	Turn     *string
	Unlock   func()
}

func Reused() *ports.LcError {
	return &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "conflict", "reason": reusedMessage}}
}

func Files(attachments []string) (string, error) {
	if attachments == nil {
		attachments = []string{}
	}
	return serdejson.MarshalString(attachments)
}

func scanOne(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(db.StrictDests(dest...)...)
}

func (s *Store) Existing(ctx context.Context, r Request) (*Existing, error) {
	var e Existing
	var found bool
	err := s.DB.Read(func(q db.CoreConn) (err error) {
		found, err = scanOne(ctx, q, ExistingSQL, []any{r.Sender, r.CRID, r.Target, r.Target, r.Cluster, r.Target}, &e.ID, &e.Text, &e.Files, &e.State, &e.Turn)
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	return &e, nil
}

func (s *Store) Create(ctx context.Context, r Request) (*Created, error) {
	files, err := Files(r.Attachments)
	if err != nil {
		return nil, err
	}
	id := db.NewULID()
	unlock, err := s.Locks.Lock(ctx, "relay-request:"+id)
	if err != nil {
		return nil, err
	}
	out, err := s.create(ctx, r, id, files)
	if err != nil {
		unlock()
		return nil, err
	}
	out.Unlock = unlock
	return out, nil
}

func (s *Store) create(ctx context.Context, r Request, id, files string) (*Created, error) {
	var inserted bool
	err := s.DB.Write(ctx, func(q db.CoreConn) error {
		origin, err := relay.OriginRequestFor(ctx, q, r.Sender)
		if err != nil {
			return err
		}
		now := db.Now()
		var redirectedAt *string
		if r.RedirectedFrom != nil {
			redirectedAt = &now
		}
		res, err := q.ExecContext(ctx, InsertSQL, id, r.Sender, r.Target, r.CRID, r.Text, files, now, r.Track, r.Cluster, r.ClusterKey, origin,
			r.RedirectedFrom, redirectedAt, redirectedAt, r.Cluster, r.Sender, r.CRID, r.Cluster)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		inserted = n == 1
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.AfterInsert != nil {
		s.AfterInsert(ctx, r.CRID)
	}
	var gotID, text, stored string
	if err := s.DB.Read(func(q db.CoreConn) error {
		found, err := scanOne(ctx, q, RereadSQL, []any{r.Sender, r.CRID, r.Target, r.Cluster, id, r.Target}, &gotID, &text, &stored)
		if err == nil && !found {
			err = sql.ErrNoRows
		}
		return err
	}); err != nil {
		return nil, err
	}
	if text != r.Text || stored != files {
		return nil, Reused()
	}
	state, turn, err := s.State(ctx, gotID)
	if err != nil {
		return nil, err
	}
	return &Created{ID: gotID, Inserted: inserted, State: state, Turn: turn}, nil
}

func (s *Store) State(ctx context.Context, id string) (string, *string, error) {
	var state string
	var turn *string
	err := s.DB.Read(func(q db.CoreConn) error {
		found, err := scanOne(ctx, q, StateSQL, []any{id}, &state, &turn)
		if err == nil && !found {
			err = sql.ErrNoRows
		}
		return err
	})
	return state, turn, err
}

func (s *Store) exec(ctx context.Context, stmt string, args ...any) (int64, error) {
	var n int64
	err := s.DB.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (s *Store) Fail(ctx context.Context, id, reason string) error {
	_, err := s.exec(ctx, FailSQL, reason, id)
	return err
}

func (s *Store) FailUndelivered(ctx context.Context, id, deliveryKey string) (bool, error) {
	n, err := s.exec(ctx, FailUndeliveredSQL, Undeliverable, id, deliveryKey)
	return n == 1, err
}

func (s *Store) AttachTurn(ctx context.Context, id, turn string) (bool, error) {
	n, err := s.exec(ctx, AttachTurnSQL, turn, turn, turn, id)
	return n > 0, err
}

func (s *Store) APIInFlight(ctx context.Context, bot string) (bool, error) {
	var v bool
	err := s.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, APIInFlightSQL, []any{bot}, &v)
		return err
	})
	return v, err
}
