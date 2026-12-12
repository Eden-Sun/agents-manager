package intents

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	MaxAttempts  int64 = 5
	HardTTLSecs  int64 = 7 * 24 * 3600
	endedKeep    int64 = 24 * 3600
	failedKeep   int64 = 30 * 24 * 3600
	columnsCount       = 13
)

type Intent struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	SubjectID   string  `json:"subject_id"`
	Host        string  `json:"host"`
	PayloadJSON string  `json:"payload_json"`
	Step        *string `json:"step"`
	Status      string  `json:"status"`
	OwnerBoot   *string `json:"owner_boot"`
	Attempts    int64   `json:"attempts"`
	LastError   *string `json:"last_error"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
	ExpiresAt   string  `json:"expires_at"`
}

func (i Intent) Payload() any {
	v, err := serdejson.DecodeAny(i.PayloadJSON)
	if err != nil {
		return nil
	}
	return v
}

type FailureInbox interface {
	PushFailed(ctx context.Context, q db.CoreConn, i Intent, err string) error
}

type SupervisorInbox struct{}

func (SupervisorInbox) PushFailed(ctx context.Context, q db.CoreConn, i Intent, why string) error {
	subject := i.SubjectID
	_, _, err := supervisorinbox.PushInboxTx(ctx, q, "intent_failed:"+i.ID, "intent_failed", nil, &subject, nil, map[string]any{
		"intent_id": i.ID, "kind": i.Kind, "subject_id": i.SubjectID, "host": i.Host,
		"attempts": i.Attempts, "last_error": why,
		"message": fmt.Sprintf("%s 沒能補完（已試 %d 次）：%s。請人工確認 %s 的狀態。", i.Kind, i.Attempts, why, i.SubjectID),
	})
	return err
}

var (
	ErrStoreMissing   = errors.New("intents: store not wired")
	ErrInboxMissing   = errors.New("intents: failure inbox not wired; refusing to fail an intent silently")
	ErrRefreshChanged = errors.New("in-progress restart intent changed while it was being refreshed")
	ErrSupersede      = errors.New("dormant restart intent changed while it was being superseded")
)

type Store struct {
	Core  *db.CoreStore
	Inbox FailureInbox

	afterRestartRead func(subject string)
}

func (s *Store) ready() error {
	if s == nil || s.Core == nil {
		return ErrStoreMissing
	}
	return nil
}

func scanIntent(sc interface{ Scan(...any) error }) (Intent, error) {
	var i Intent
	var step, owner, lastErr sql.NullString
	err := sc.Scan(&i.ID, &i.Kind, &i.SubjectID, &i.Host, &i.PayloadJSON, &step, &i.Status, &owner, &i.Attempts, &lastErr, &i.CreatedAt, &i.UpdatedAt, &i.ExpiresAt)
	i.Step, i.OwnerBoot, i.LastError = ptr(step), ptr(owner), ptr(lastErr)
	return i, err
}

func ptr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	v := n.String
	return &v
}

func queryIntents(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]Intent, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if len(cols) != columnsCount {
		return nil, fmt.Errorf("intents: expected %d columns, got %d", columnsCount, len(cols))
	}
	var out []Intent
	for rows.Next() {
		i, err := scanIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func queryOne(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*Intent, error) {
	all, err := queryIntents(ctx, q, stmt, args...)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &all[0], nil
}

func scalar(ctx context.Context, q db.CoreConn, dst any, stmt string, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(dst); err != nil {
			return err
		}
	}
	return rows.Err()
}

func encode(payload any) (string, error) {
	if payload == nil {
		return "null", nil
	}
	b, err := serdejson.MarshalSorted(payload)
	return string(b), err
}

func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) Get(ctx context.Context, id string) (*Intent, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	var out *Intent
	err := s.Core.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryOne(ctx, q, sqlGet, id)
		return err
	})
	return out, err
}

func InsertPendingOn(ctx context.Context, q db.CoreConn, kind, subject, host string, payload any, ttlSecs int64) (string, error) {
	body, err := encode(payload)
	if err != nil {
		return "", err
	}
	now, id := db.Now(), db.NewULID()
	_, err = q.ExecContext(ctx, sqlInsertPending, id, kind, subject, host, body, now, now, db.IsoIn(ttlSecs))
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) PrepareRestart(ctx context.Context, subject, host string, payload any, ttlSecs int64, boot string) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	body, err := encode(payload)
	if err != nil {
		return "", err
	}
	var id string
	err = s.Core.Write(ctx, func(q db.CoreConn) error {
		existing, err := queryOne(ctx, q, sqlOpenRestart, subject)
		if err != nil {
			return err
		}
		if s.afterRestartRead != nil {
			s.afterRestartRead(subject)
		}
		now := db.Now()
		switch {
		case existing != nil && existing.Status == "running" && existing.OwnerBoot != nil && *existing.OwnerBoot == boot:
			n, err := affected(q.ExecContext(ctx, sqlRefreshRestart, host, body, now, db.IsoIn(ttlSecs), existing.ID, boot))
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrRefreshChanged
			}
			id = existing.ID
			return nil
		case existing != nil:
			n, err := affected(q.ExecContext(ctx, sqlSupersede, now, existing.ID))
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrSupersede
			}
		}
		id, err = InsertPendingOn(ctx, q, "restart", subject, host, payload, ttlSecs)
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func RecordDone(ctx context.Context, q db.CoreConn, kind, subject, host string, payload any) (string, error) {
	body, err := encode(payload)
	if err != nil {
		return "", err
	}
	now, id := db.Now(), db.NewULID()
	if _, err := q.ExecContext(ctx, sqlInsertDone, id, kind, subject, host, body, now, now, now); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) exec(ctx context.Context, stmt string, args ...any) (int64, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	var n int64
	err := s.Core.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = affected(q.ExecContext(ctx, stmt, args...))
		return err
	})
	return n, err
}

func (s *Store) Claim(ctx context.Context, id, boot string) (bool, error) {
	n, err := s.exec(ctx, sqlClaim, boot, db.Now(), id)
	return n == 1, err
}

func (s *Store) ClaimPromoteRecovery(ctx context.Context, id, boot string) (bool, error) {
	const promoteRecoveryTTLSeconds = 60 * 60
	n, err := s.exec(ctx, sqlClaimPromoteRecovery, boot, db.Now(), id, db.IsoIn(promoteRecoveryTTLSeconds))
	return n == 1, err
}

func (s *Store) InsertClaimed(ctx context.Context, kind, subject, host string, payload any, ttlSecs int64, boot string) (string, bool, error) {
	if err := s.ready(); err != nil {
		return "", false, err
	}
	body, err := encode(payload)
	if err != nil {
		return "", false, err
	}
	var id string
	var claimed bool
	err = s.Core.Write(ctx, func(q db.CoreConn) error {
		var existing sql.NullString
		if err := scalar(ctx, q, &existing, sqlOpenID, kind, subject); err != nil {
			return err
		}
		now := db.Now()
		if existing.Valid {
			n, err := affected(q.ExecContext(ctx, sqlClaim, boot, now, existing.String))
			id, claimed = existing.String, n == 1
			return err
		}
		id, claimed = db.NewULID(), true
		_, err := q.ExecContext(ctx, sqlInsertClaimed, id, kind, subject, host, body, boot, now, now, db.IsoIn(ttlSecs))
		return err
	})
	if err != nil {
		return "", false, err
	}
	return id, claimed, nil
}

func (s *Store) finish(ctx context.Context, id, status string, why *string) (bool, error) {
	var w any
	if why != nil {
		w = *why
	}
	n, err := s.exec(ctx, sqlFinish, status, w, db.Now(), id)
	return n == 1, err
}

func (s *Store) Complete(ctx context.Context, id string) (bool, error) {
	return s.finish(ctx, id, "done", nil)
}

func (s *Store) Abandon(ctx context.Context, id, why string) (bool, error) {
	return s.finish(ctx, id, "abandoned", &why)
}

func (s *Store) Fail(ctx context.Context, id, why string) (bool, error) {
	return s.finish(ctx, id, "failed", &why)
}

func (s *Store) FailAndNotify(ctx context.Context, id, why string) (bool, error) {
	return s.failAndNotify(ctx, id, why, nil)
}

func (s *Store) failAndNotify(ctx context.Context, id, why string, expired *Intent) (bool, error) {
	if err := s.ready(); err != nil {
		return false, err
	}
	if s.Inbox == nil {
		return false, ErrInboxMissing
	}
	i, err := s.Get(ctx, id)
	if err != nil || i == nil {
		return false, err
	}
	var n int64
	err = s.Core.Write(ctx, func(q db.CoreConn) error {
		var err error
		stmt := sqlFail
		args := []any{why, db.Now(), id}
		if expired != nil && expired.Kind == "promote" {
			stmt += " AND expires_at=? AND owner_boot IS ? AND step IS ?"
			args = append(args, expired.ExpiresAt, expired.OwnerBoot, expired.Step)
		}
		n, err = affected(q.ExecContext(ctx, stmt, args...))
		if err != nil || n != 1 {
			return err
		}
		return s.Inbox.PushFailed(ctx, q, *i, why)
	})
	return err == nil && n == 1, err
}

func (s *Store) RecordFailure(ctx context.Context, id, why string) (bool, error) {
	if err := s.ready(); err != nil {
		return false, err
	}
	var attempts sql.NullInt64
	if err := s.Core.Read(func(q db.CoreConn) error {
		return scalar(ctx, q, &attempts, sqlAttempts, id)
	}); err != nil {
		return false, err
	}
	if attempts.Int64 >= MaxAttempts {
		return s.FailAndNotify(ctx, id, why)
	}
	_, err := s.exec(ctx, sqlRequeue, why, db.Now(), id)
	return false, err
}

func (s *Store) RecordPromoteRecoveryFailure(ctx context.Context, id, boot, why string) (bool, error) {
	if err := s.ready(); err != nil {
		return false, err
	}
	var gaveUp bool
	err := s.Core.Write(ctx, func(q db.CoreConn) error {
		i, err := queryOne(ctx, q, sqlRecordPromoteRecoveryFailure, why, db.Now(), MaxAttempts, id, boot)
		if err != nil || i == nil {
			return err
		}
		gaveUp = i.Status == "failed"
		if !gaveUp {
			return nil
		}
		if s.Inbox == nil {
			return ErrInboxMissing
		}
		return s.Inbox.PushFailed(ctx, q, *i, why)
	})
	return err == nil && gaveUp, err
}

func (s *Store) RecordFailureOnOwned(ctx context.Context, id, boot, why string) (bool, error) {
	n, err := s.exec(ctx, sqlRequeueOwned, why, db.Now(), id, boot)
	return n == 1, err
}

func (s *Store) list(ctx context.Context, stmt string, args ...any) ([]Intent, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	var out []Intent
	err := s.Core.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryIntents(ctx, q, stmt, args...)
		return err
	})
	return out, err
}

func (s *Store) Open(ctx context.Context) ([]Intent, error) { return s.list(ctx, sqlOpen) }

func (s *Store) Recent(ctx context.Context, limit int64) ([]Intent, error) {
	return s.list(ctx, sqlRecent, limit)
}

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func (s *Store) ExpireOverdue(ctx context.Context, now, boot string, knownHosts []string) ([]Intent, error) {
	open, err := s.Open(ctx)
	if err != nil {
		return nil, err
	}
	hardCutoff := db.IsoIn(-HardTTLSecs)
	var out []Intent
	for _, i := range open {
		overdue := cmpTS(i.ExpiresAt, now) <= 0
		owned := i.OwnerBoot != nil && *i.OwnerBoot == boot
		if i.Kind == "promote" && ((i.Step != nil && *i.Step == "preserve") || (owned && !overdue)) {
			continue
		}
		why := ""
		switch {
		case cmpTS(i.CreatedAt, hardCutoff) <= 0:
			why = fmt.Sprintf("still not completed %d days after it was committed; giving up", HardTTLSecs/86_400)
		case !overdue:
		case owned:
			why = "expired before it could be completed"
		case len(knownHosts) > 0 && !contains(knownHosts, i.Host):
			why = fmt.Sprintf("host `%s` is no longer configured; nobody will ever complete this", i.Host)
		}
		if why == "" {
			continue
		}
		failed, err := s.failAndNotify(ctx, i.ID, why, &i)
		if err != nil {
			return out, err
		}
		if failed {
			out = append(out, i)
		}
	}
	return out, nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func tsSQL(col string) string {
	return "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', " + col + "), " + col + ")"
}

func (s *Store) SweepFinished(ctx context.Context) (int64, error) {
	ts := tsSQL("updated_at")
	a, err := s.exec(ctx, strings.Replace(sqlSweepEndedTmpl, "{ts}", ts, 1), db.IsoIn(-endedKeep))
	if err != nil {
		return 0, err
	}
	b, err := s.exec(ctx, strings.Replace(sqlSweepFailedTmpl, "{ts}", ts, 1), db.IsoIn(-failedKeep))
	return a + b, err
}

func (s *Store) BeginPromote(ctx context.Context, subject, host, boot string, payload any, ttl int64) (string, error) {
	body, err := encode(payload)
	if err != nil {
		return "", err
	}
	id, now := db.NewULID(), db.Now()
	n, err := s.exec(ctx, `INSERT INTO intents (id,kind,subject_id,host,payload_json,step,status,owner_boot,attempts,created_at,updated_at,expires_at)
 SELECT ?,'promote',?,?,?,'staging','running',?,1,?,?,?
 WHERE NOT EXISTS (SELECT 1 FROM intents WHERE kind='promote' AND subject_id=? AND status IN ('pending','running'))`, id, subject, host, body, boot, now, now, db.IsoIn(ttl), subject)
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", errors.New("previous promote still pending")
	}
	return id, nil
}

func (s *Store) SavePromote(ctx context.Context, id, boot, step string, payload any) error {
	body, err := encode(payload)
	if err != nil {
		return err
	}
	n, err := s.exec(ctx, `UPDATE intents SET step=?,payload_json=?,updated_at=? WHERE id=? AND kind='promote' AND status='running' AND owner_boot=? AND (step IS NULL OR step!='preserve' OR ?='preserve')`, step, body, db.Now(), id, boot, step)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("promote no longer owned")
	}
	return nil
}
