package store

import (
	"context"
	"crypto/subtle"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Lease struct {
	Resource     string  `db:"resource"`
	Owner        *string `db:"owner"`
	ApprovalID   *string `db:"approval_id"`
	Fence        int64   `db:"fence"`
	TargetCommit *string `db:"target_commit"`
	AcquiredAt   *string `db:"acquired_at"`
	ExpiresAt    *string `db:"expires_at"`
	ReleasedAt   *string `db:"released_at"`
	LeaseToken   *string `db:"lease_token"`
	DetailJSON   string  `db:"detail_json"`
}

func (l Lease) HeldAt(now string) bool {
	return l.ReleasedAt == nil && l.ExpiresAt != nil && CmpTS(*l.ExpiresAt, now) > 0
}

func (l Lease) ToJSON(now string) map[string]any {
	return map[string]any{
		"resource":      l.Resource,
		"owner":         l.Owner,
		"approval_id":   l.ApprovalID,
		"fence":         l.Fence,
		"target_commit": l.TargetCommit,
		"acquired_at":   l.AcquiredAt,
		"expires_at":    l.ExpiresAt,
		"released_at":   l.ReleasedAt,
		"held":          l.HeldAt(now),
	}
}

func LeaseByResource(ctx context.Context, s *db.CoreStore, resource string) (*Lease, error) {
	var out *Lease
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryFirst[Lease](ctx, q, selectLease, resource)
		return err
	})
	return out, err
}

type LeaseProofKind int

const (
	LeaseProofToken LeaseProofKind = iota
	LeaseProofAbsent
	LeaseProofForced
)

type LeaseProof struct {
	Kind  LeaseProofKind
	Token string
}

func (p LeaseProof) Allows(stored *string) bool {
	switch {
	case p.Kind == LeaseProofForced:
		return true
	case stored == nil:
		return true
	case p.Kind == LeaseProofAbsent:
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p.Token), []byte(*stored)) == 1
}

func (p LeaseProof) IsForced() bool {
	return p.Kind == LeaseProofForced
}

type AcquireLeaseRequest struct {
	Resource      string
	Owner         string
	ApprovalID    *string
	TargetCommit  *string
	ExpiresAt     string
	QuietDelivery bool
	ExcludeBot    *string
	Detail        map[string]any
}

func AcquireLease(ctx context.Context, s *db.CoreStore, req AcquireLeaseRequest) (*Lease, error) {
	now := db.Now()
	if err := update(ctx, s, insertLeaseIfMissing, req.Resource, now); err != nil {
		return nil, err
	}
	expiresSQL := tsSQL("expires_at")
	var stale *string
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		stale, err = optionalStringNullable(ctx, q, strings.ReplaceAll(staleLeaseApproval, "{expires_sql}", expiresSQL), req.Resource, now)
		return err
	}); err != nil {
		return nil, err
	}
	quiet := ""
	switch {
	case !req.QuietDelivery:
	case req.ExcludeBot != nil:
		quiet = " AND NOT EXISTS (" + deliveryCriticalExceptSQL() + ")"
	default:
		quiet = " AND NOT EXISTS (" + deliveryCriticalAnywhereSQL() + ")"
	}
	detail, err := serdejson.MarshalSortedString(req.Detail)
	if err != nil {
		return nil, err
	}
	stmt := strings.NewReplacer("{expires_sql}", expiresSQL, "{quiet}", quiet).Replace(acquireLeaseSQL)
	token := NewToken()
	args := []any{req.Owner, req.ApprovalID, req.TargetCommit, now, req.ExpiresAt, token, detail, req.Resource, now}
	if req.QuietDelivery && req.ExcludeBot != nil {
		args = append(args, *req.ExcludeBot)
	}
	var n int64
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, stmt, args...)
		return err
	}); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	if stale != nil && (req.ApprovalID == nil || *stale != *req.ApprovalID) {
		_, _ = DecideApprovalFrom(ctx, s, *stale, "approved", "consumed", "daemon", strPtr("lease expired"), nil)
	}
	return LeaseByResource(ctx, s, req.Resource)
}

func ReleaseLease(ctx context.Context, s *db.CoreStore, resource, owner string, fence int64) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, releaseLeaseSQL, db.Now(), resource, owner, fence)
		return err
	})
	return n > 0, err
}

func RenewLease(ctx context.Context, s *db.CoreStore, resource, owner string, fence int64, expiresAt string) (bool, error) {
	var n int64
	stmt := strings.ReplaceAll(renewLeaseSQL, "{held_until}", tsSQL("expires_at"))
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, stmt, expiresAt, resource, owner, fence, db.Now())
		return err
	})
	return n > 0, err
}

func LeaseToken(ctx context.Context, s *db.CoreStore, resource string) (*string, error) {
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = optionalStringNullable(ctx, q, selectLeaseToken, resource)
		return err
	})
	return out, err
}

func ForceReleaseLease(ctx context.Context, s *db.CoreStore, resource string, fence int64) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, forceReleaseLeaseSQL, db.Now(), resource, fence)
		return err
	})
	return n > 0, err
}

func ClearRestartHolds(ctx context.Context, s *db.CoreStore) (int64, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, clearRestartHoldsSQL, db.Now())
		return err
	})
	return n, err
}

func optionalStringNullable(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var v *string
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return nil, fmt.Errorf("read first column: %w", err)
	}
	return v, nil
}

func strPtr(s string) *string {
	return &s
}
