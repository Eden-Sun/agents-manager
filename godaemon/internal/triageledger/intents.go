package triageledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	ActionCreate  = "create"
	ActionComment = "comment"
)

var errIntentMissing = errors.New("publish intent 寫入後讀不到")

type PublishIntent struct {
	Action       string
	TargetNumber *int64
	CreatedAt    string
}

type RecentCreateIntent struct {
	Kind      string
	Version   string
	Marker    string
	CreatedAt string
}

const intentSQL = "SELECT action, target_number, created_at FROM release_triage_publish_intents WHERE kind = ? AND version = ? AND marker = ?"

func readIntent(ctx context.Context, q Querier, kind, version, marker string) (*PublishIntent, error) {
	rows, err := q.QueryContext(ctx, intentSQL, kind, version, marker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var in PublishIntent
	var target sql.NullInt64
	if err := rows.Scan(db.StrictDests(&in.Action, &target, &in.CreatedAt)...); err != nil {
		return nil, err
	}
	if target.Valid {
		in.TargetNumber = &target.Int64
	}
	if in.Action != ActionCreate && in.Action != ActionComment {
		return nil, fmt.Errorf("帳本裡有不認得的 publish intent `%s`", in.Action)
	}
	if (in.Action == ActionCreate) != (in.TargetNumber == nil) {
		return nil, errors.New("帳本裡的 publish intent action 與 target 不一致")
	}
	return &in, rows.Err()
}

func EnsurePublishIntent(ctx context.Context, s Store, kind, version, marker, action string, target *int64) (PublishIntent, error) {
	if (action == ActionCreate) != (target == nil) {
		return PublishIntent{}, errors.New("publish intent action 與 target 不一致")
	}
	var targetArg any
	if target != nil {
		targetArg = *target
	}
	var out PublishIntent
	err := s.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO release_triage_publish_intents (kind, version, marker, action, target_number, created_at)
         VALUES (?, ?, ?, ?, ?, ?)
         ON CONFLICT (kind, version, marker) DO NOTHING`, kind, version, marker, action, targetArg, NowTS()); err != nil {
			return err
		}
		in, err := readIntent(ctx, q, kind, version, marker)
		if err != nil {
			return err
		}
		if in == nil {
			return errIntentMissing
		}
		sameTarget := (in.TargetNumber == nil) == (target == nil) && (target == nil || *in.TargetNumber == *target)
		if in.Action != action || !sameTarget {
			return fmt.Errorf("publish intent `%s` conflicts with its recorded action or target", marker)
		}
		out = *in
		return nil
	})
	if err != nil {
		return PublishIntent{}, err
	}
	return out, nil
}

func ReadPublishIntent(ctx context.Context, s Store, kind, version, marker string) (*PublishIntent, error) {
	var out *PublishIntent
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = readIntent(ctx, q, kind, version, marker)
		return err
	})
	return out, err
}

func RecentCreateIntents(ctx context.Context, s Store) ([]RecentCreateIntent, error) {
	cutoff := time.Now().UTC().Add(-24 * time.Hour).Format(nanoLayout)
	var out []RecentCreateIntent
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT kind, version, marker, created_at FROM release_triage_publish_intents
         WHERE action = 'create' AND created_at >= ? ORDER BY created_at`, cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r RecentCreateIntent
			if err := rows.Scan(db.StrictDests(&r.Kind, &r.Version, &r.Marker, &r.CreatedAt)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
