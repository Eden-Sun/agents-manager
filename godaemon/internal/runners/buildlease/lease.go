package buildlease

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
)

const (
	StaleWaiting   = 60 * time.Second
	FIFOLiveWaiter = 20 * time.Second
	MaxRowsPerBot  = 32
	MaxFieldChars  = 200
	RetryAfterSecs = 5

	sqlReapExpiredHeld  = "DELETE FROM build_slots WHERE status = 'held' AND expires_at <= ?"
	sqlReapStaleWaiting = "DELETE FROM build_slots WHERE status = 'waiting' AND last_seen <= ?"
	sqlSlotRow          = "SELECT token, bot_id, status, since, expires_at FROM build_slots WHERE holder = ?"
	sqlRowsOfBot        = "SELECT COUNT(*) FROM build_slots WHERE bot_id = ?"
	sqlHeldCount        = "SELECT COUNT(*) FROM build_slots WHERE status = 'held'"
	sqlAhead            = "SELECT since, holder FROM build_slots WHERE status = 'waiting' AND holder != ? AND last_seen > ? ORDER BY since, holder LIMIT 1"
	sqlGrant            = `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at)
                 VALUES (?,?,?,?,?, 'held', ?, ?, ?)
                 ON CONFLICT(holder) DO UPDATE SET
                   token = excluded.token, bot_id = excluded.bot_id, purpose = excluded.purpose, host = excluded.host,
                   status = 'held', since = excluded.since, last_seen = excluded.last_seen, expires_at = excluded.expires_at`
	sqlMarkWaiting = `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at)
         VALUES (?,'',?,?,?, 'waiting', ?, ?, NULL)
         ON CONFLICT(holder) DO UPDATE SET
           bot_id = excluded.bot_id, purpose = excluded.purpose, host = excluded.host,
           status = 'waiting', last_seen = excluded.last_seen, expires_at = NULL`
	sqlRenew           = "UPDATE build_slots SET expires_at = ?, last_seen = ? WHERE holder = ? AND token = ? AND status = 'held' AND expires_at = ?"
	sqlCancelWaitOfBot = "DELETE FROM build_slots WHERE holder = ? AND status = 'waiting' AND bot_id = ?"
	sqlCancelWait      = "DELETE FROM build_slots WHERE holder = ? AND status = 'waiting'"
	sqlReleaseHeld     = "DELETE FROM build_slots WHERE holder = ? AND status = 'held' AND token = ?"
)

type Kind int

const (
	Granted Kind = iota
	Waiting
	HolderOwnedByAnotherBot
	TooManyForBot
)

type Acquired struct {
	Kind      Kind
	Token     string
	ExpiresAt string
	Active    int
	Since     string
}

type RenewErr int

const (
	Renewed RenewErr = iota
	NotFound
	TokenMismatch
)

type Lease struct {
	Store  *db.CoreStore
	Lock   sync.Locker
	Config func() buildcounts.Build
}

type slotRow struct {
	token     string
	botID     sql.NullString
	status    string
	since     string
	expiresAt sql.NullString
}

var criticalHook = func(string) {}

func (l Lease) exec(ctx context.Context, stmt string, args ...any) error {
	return l.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func NewToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("build slot token: %v", err))
	}
	return hex.EncodeToString(b[:])
}

func cutoffBefore(age time.Duration) string {
	return db.IsoIn(-int64(age / time.Second))
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func scanOne(ctx context.Context, q db.CoreConn, stmt string, args []any, dst ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(db.StrictDests(dst...)...); err != nil {
		return err
	}
	return rows.Close()
}

func fetchRow(ctx context.Context, q db.CoreConn, holder string) (*slotRow, error) {
	var r slotRow
	err := scanOne(ctx, q, sqlSlotRow, []any{holder}, &r.token, &r.botID, &r.status, &r.since, &r.expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func count(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	var n int64
	err := scanOne(ctx, q, stmt, args, &n)
	return n, err
}

func (l Lease) Acquire(ctx context.Context, holder string, botID *string, purpose, host string) (Acquired, error) {
	l.Lock.Lock()
	defer l.Lock.Unlock()
	cfg := l.Config()
	max := cfg.EffectiveMaxConcurrent()
	now := db.Now()
	if err := l.exec(ctx, sqlReapExpiredHeld, now); err != nil {
		return Acquired{}, err
	}
	if err := l.exec(ctx, sqlReapStaleWaiting, cutoffBefore(StaleWaiting)); err != nil {
		return Acquired{}, err
	}
	var out Acquired
	err := l.Store.Write(ctx, func(q db.CoreConn) error {
		criticalHook("acquire")
		existing, err := fetchRow(ctx, q, holder)
		if err != nil {
			return err
		}
		if botID != nil && existing != nil && (!existing.botID.Valid || existing.botID.String != *botID) {
			out = Acquired{Kind: HolderOwnedByAnotherBot}
			return nil
		}
		if botID != nil && existing == nil {
			rows, err := count(ctx, q, sqlRowsOfBot, *botID)
			if err != nil {
				return err
			}
			if rows >= MaxRowsPerBot {
				out = Acquired{Kind: TooManyForBot}
				return nil
			}
		}
		if existing != nil && existing.status == "held" && existing.expiresAt.Valid && existing.expiresAt.String > now {
			out = Acquired{Kind: Granted, Token: existing.token, ExpiresAt: existing.expiresAt.String}
			return nil
		}
		held, err := count(ctx, q, sqlHeldCount)
		if err != nil {
			return err
		}
		mySince := now
		if existing != nil && existing.status == "waiting" {
			mySince = existing.since
		}
		if uint64(held) < max {
			var aheadSince, aheadHolder string
			err := scanOne(ctx, q, sqlAhead, []any{holder, cutoffBefore(FIFOLiveWaiter)}, &aheadSince, &aheadHolder)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			someoneIsAhead := err == nil && (aheadSince < mySince || (aheadSince == mySince && aheadHolder < holder))
			if !someoneIsAhead {
				token := NewToken()
				expiresAt := db.IsoIn(cfg.LeaseTTLSecs)
				if _, err := q.ExecContext(ctx, sqlGrant, holder, token, nullable(botID), purpose, host, now, now, expiresAt); err != nil {
					return err
				}
				out = Acquired{Kind: Granted, Token: token, ExpiresAt: expiresAt}
				return nil
			}
		}
		if _, err := q.ExecContext(ctx, sqlMarkWaiting, holder, nullable(botID), purpose, host, mySince, now); err != nil {
			return err
		}
		out = Acquired{Kind: Waiting, Active: int(held), Since: mySince}
		return nil
	})
	if err != nil {
		return Acquired{}, err
	}
	return out, nil
}

func (l Lease) Renew(ctx context.Context, holder, token string) (string, RenewErr, error) {
	l.Lock.Lock()
	defer l.Lock.Unlock()
	cfg := l.Config()
	var expiresAt string
	result := NotFound
	err := l.Store.Write(ctx, func(q db.CoreConn) error {
		criticalHook("renew")
		now := db.Now()
		row, err := fetchRow(ctx, q, holder)
		if err != nil || row == nil {
			return err
		}
		if row.status != "held" || !row.expiresAt.Valid || row.expiresAt.String <= now {
			return nil
		}
		if subtle.ConstantTimeCompare([]byte(row.token), []byte(token)) != 1 {
			result = TokenMismatch
			return nil
		}
		next := db.IsoIn(cfg.LeaseTTLSecs)
		res, err := q.ExecContext(ctx, sqlRenew, next, now, holder, token, row.expiresAt.String)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		switch n {
		case 0:
		case 1:
			result, expiresAt = Renewed, next
		default:
			return fmt.Errorf("renew updated %d build-slot rows for one holder", n)
		}
		return nil
	})
	if err != nil {
		return "", NotFound, err
	}
	return expiresAt, result, nil
}

func (l Lease) Release(ctx context.Context, holder, token string) error {
	return l.ReleaseAs(ctx, holder, token, nil)
}

func (l Lease) ReleaseAs(ctx context.Context, holder, token string, botID *string) error {
	l.Lock.Lock()
	defer l.Lock.Unlock()
	return l.Store.Write(ctx, func(q db.CoreConn) error {
		criticalHook("release")
		var err error
		switch {
		case token != "":
			_, err = q.ExecContext(ctx, sqlReleaseHeld, holder, token)
		case botID != nil:
			_, err = q.ExecContext(ctx, sqlCancelWaitOfBot, holder, *botID)
		default:
			_, err = q.ExecContext(ctx, sqlCancelWait, holder)
		}
		return err
	})
}
