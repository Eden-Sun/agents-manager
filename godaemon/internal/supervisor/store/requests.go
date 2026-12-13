package store

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Request struct {
	ID        string
	Source    string
	SourceKey *string
	Text      string
	Status    string
	CreatedAt string
}

func UpsertRequest(ctx context.Context, s *db.CoreStore, source string, sourceKey *string, text string) (string, error) {
	key := nonBlank(sourceKey)
	if key != nil {
		var found *string
		if err := s.Read(func(q db.CoreConn) error {
			var err error
			found, err = optionalString(ctx, q, selectRequestByKey, SupervisorID, *key)
			return err
		}); err != nil {
			return "", err
		}
		if found != nil {
			return *found, nil
		}
	}
	id := db.NewULID()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, insertRequest, id, SupervisorID, source, key, text, db.Now())
		return err
	}); err != nil {
		return "", err
	}
	return id, nil
}

func Requests(ctx context.Context, s *db.CoreStore, limit int64) ([]Request, error) {
	var out []Request
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, listRequests, SupervisorID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Request
			if err := rows.Scan(db.StrictDests(&r.ID, &r.Source, &r.SourceKey, &r.Text, &r.Status, &r.CreatedAt)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func nonBlank(p *string) *string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return nil
	}
	return p
}
