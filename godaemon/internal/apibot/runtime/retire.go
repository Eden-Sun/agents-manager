package runtime

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	RetireIdentityMismatch RetireError = "identity_mismatch"
	RetireStorage          RetireError = "storage"

	sqlRetireCandidate = "SELECT s.bot_id,s.id,s.owner_run_id,s.owner_turn_id,s.generation,s.revision,s.expires_at,s.retired_at,b.deleted_at FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id=? AND s.bot_id=? AND s.generation=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL AND s.retired_at IS NULL"
	sqlSessionExists   = "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE id=?)"
	sqlHasReceipt      = "SELECT EXISTS(SELECT 1 FROM api_bot_join_receipts WHERE session_id=?)"
	sqlReceiptPage     = "SELECT j.turn_id,j.revision,j.generation,j.bot_id,j.run_id,j.outcome,j.state, EXISTS(SELECT 1 FROM runs r JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id WHERE r.id=j.run_id AND r.bot_id=j.bot_id AND r.state IN ('stopped','exited') AND t.id=j.turn_id AND c.bot_id=j.bot_id AND t.delivery='ok' AND ((j.outcome='completed' AND t.status='completed' AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=1 AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.conversation_id=c.id AND m.role='assistant' AND m.source='transcript' AND m.incomplete=0 AND m.rewound_at IS NULL AND m.content=j.final_text)) OR (j.outcome IN ('failed','cancelled') AND t.status='failed' AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=0))) FROM api_bot_join_receipts j WHERE j.session_id=? AND (? IS NULL OR j.turn_id>?) ORDER BY j.turn_id LIMIT 64"

	retentionStorage = "api_retention_storage"
)

type FreshTarget struct {
	SessionID  string
	Generation int64
}

func RetentionProve(ctx context.Context, q db.CoreConn, c db.SessionRow) string {
	var has bool
	if ok, err := scanRow(ctx, q, sqlHasReceipt, []any{c.ID}, &has); err != nil || !ok {
		return retentionStorage
	}
	if !has {
		return "api_retention_no_receipt"
	}
	if c.OwnerRunID == nil || c.OwnerTurnID == nil {
		return "api_retention_inconsistent"
	}
	var cursor *string
	count := 0
	ownerSeen := false
	revisions := map[int64]bool{}
	for {
		rows, err := q.QueryContext(ctx, sqlReceiptPage, c.ID, cursor, cursor)
		if err != nil {
			return retentionStorage
		}
		n := 0
		var last string
		reason := ""
		for rows.Next() {
			var turn, bot, run, outcome, state string
			var revision, generation int64
			var valid bool
			if err := rows.Scan(db.StrictDests(&turn, &revision, &generation, &bot, &run, &outcome, &state, &valid)...); err != nil {
				reason = retentionStorage
				break
			}
			n++
			last = turn
			count++
			switch {
			case count > 4096:
				reason = "api_retention_evidence_bound"
			case revisions[revision]:
				reason = "api_retention_inconsistent"
			case state == "pending":
				reason = "api_retention_pending"
			case state == "fenced":
				reason = "api_retention_fenced"
			case state != "applied" || !valid || bot != c.BotID:
				reason = "api_retention_inconsistent"
			case turn == *c.OwnerTurnID:
				if ownerSeen || run != *c.OwnerRunID || generation != c.Generation || revision != c.Revision {
					reason = "api_retention_inconsistent"
				}
				ownerSeen = true
			case revision >= c.Revision:
				reason = "api_retention_inconsistent"
			}
			revisions[revision] = true
			if reason != "" {
				break
			}
		}
		if reason == "" && rows.Err() != nil {
			reason = retentionStorage
		}
		rows.Close()
		if reason != "" {
			return reason
		}
		if n == 0 {
			break
		}
		cursor = &last
		if n < 64 {
			break
		}
	}
	if count == 0 {
		return "api_retention_no_receipt"
	}
	if !ownerSeen {
		return "api_retention_inconsistent"
	}
	return ""
}

func scanRow(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Err()
}

func retireCandidateOn(ctx context.Context, q db.CoreConn, bot string, t FreshTarget) (*db.SessionRow, error) {
	var c db.SessionRow
	ok, err := scanRow(ctx, q, sqlRetireCandidate, []any{t.SessionID, bot, t.Generation},
		&c.BotID, &c.ID, &c.OwnerRunID, &c.OwnerTurnID, &c.Generation, &c.Revision, &c.ExpiresAt, &c.RetiredAt, &c.DeletedAt)
	if err != nil {
		return nil, RetireStorage
	}
	if !ok {
		return nil, nil
	}
	return &c, nil
}

func sameCandidate(a, b *db.SessionRow) bool {
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a != nil && b != nil && a.BotID == b.BotID && a.ID == b.ID && eq(a.OwnerRunID, b.OwnerRunID) && eq(a.OwnerTurnID, b.OwnerTurnID) &&
		a.Generation == b.Generation && a.Revision == b.Revision && a.ExpiresAt == b.ExpiresAt && eq(a.RetiredAt, b.RetiredAt) && eq(a.DeletedAt, b.DeletedAt)
}

func (n *Native) ExplicitRetire(ctx context.Context, bot string, target FreshTarget) error {
	if !n.ready() {
		return RetireUnconfirmed
	}
	return detached(n, ctx, error(RetireUnconfirmed), func(ctx context.Context) error {
		rt := n.deps.Runtime
		if !rt.Ready() || rt.ShuttingDown() {
			return RetireBusy
		}
		if target.SessionID == "" || target.Generation <= 0 {
			return RetireIdentityMismatch
		}
		lock, err := n.acquire(ctx, bot)
		if err != nil {
			return err
		}
		defer lock.Unlock()
		return n.retireLocked(ctx, lock, target)
	})
}

func (n *Native) retireLocked(ctx context.Context, lock ports.BotLockGuard, target FreshTarget) error {
	rt := n.deps.Runtime
	bot := lock.BotID()
	if !rt.Ready() || rt.ShuttingDown() {
		return RetireBusy
	}
	if target.SessionID == "" || target.Generation <= 0 {
		return RetireIdentityMismatch
	}
	if rt.ExplicitRetireQuarantined(bot) {
		return RetireUnconfirmed
	}
	read := func() (*db.SessionRow, error) {
		var c *db.SessionRow
		var err error
		if rerr := n.deps.Store.Read(func(q db.CoreConn) error {
			c, err = retireCandidateOn(ctx, q, bot, target)
			return nil
		}); rerr != nil {
			return nil, RetireStorage
		}
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, RetireUnconfirmed
		}
		return c, nil
	}
	initial, err := read()
	if err != nil {
		return err
	}
	if initial.OwnerRunID == nil || initial.OwnerTurnID == nil {
		slog.Warn("explicit retire unresolved", "bot", bot, "reason", "api_retire_unresolved", "gate", "no_owner_run_turn")
		return RetireUnresolved
	}
	var active *db.Run
	if rerr := n.deps.Store.Read(func(q db.CoreConn) error {
		active, err = db.ActiveRun(ctx, q, bot)
		return err
	}); rerr != nil {
		return RetireStorage
	}
	if active != nil {
		if active.ID != *initial.OwnerRunID {
			slog.Warn("explicit retire busy", "bot", bot, "active_run", active.ID, "owner_run", *initial.OwnerRunID, "reason", "api_retire_busy", "gate", "active_run_not_owner")
			return RetireBusy
		}
		if _, err := n.deps.Stopper.StopBotLocked(ctx, lock); err != nil {
			return RetireUnconfirmed
		}
	}
	snapshot, err := read()
	if err != nil {
		return err
	}
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	if !eq(snapshot.OwnerRunID, initial.OwnerRunID) || !eq(snapshot.OwnerTurnID, initial.OwnerTurnID) {
		return RetireUnconfirmed
	}
	guard, err := rt.ExplicitRetireGuard(ctx, RetireCandidate{BotID: snapshot.BotID, SessionID: snapshot.ID, RunID: snapshot.OwnerRunID,
		TurnID: snapshot.OwnerTurnID, Generation: snapshot.Generation, Revision: snapshot.Revision})
	if err != nil {
		return err
	}
	defer guard.Release()
	token := rt.BeginExplicitRetire(guard)
	if token == nil {
		return RetireUnconfirmed
	}
	errShutdown := errors.New("shutdown before commit")
	var actionErr error
	werr := n.deps.Store.Write(ctx, func(q db.CoreConn) error {
		current, err := retireCandidateOn(ctx, q, bot, target)
		if err != nil {
			actionErr = err
			return err
		}
		if !sameCandidate(current, snapshot) {
			actionErr = RetireUnconfirmed
			return actionErr
		}
		if reason := RetentionProve(ctx, q, *snapshot); reason != "" {
			actionErr = RetireUnresolved
			if reason == retentionStorage {
				actionErr = RetireStorage
			}
			return actionErr
		}
		changed, err := db.ExplicitRetireDeleteOn(ctx, q, *snapshot, db.Now())
		if err != nil {
			actionErr = RetireStorage
			return actionErr
		}
		if !changed {
			actionErr = RetireUnconfirmed
			return actionErr
		}
		rt.race("api_fresh_before_commit", target.SessionID)
		if rt.ShuttingDown() {
			actionErr = errShutdown
			return actionErr
		}
		return nil
	})
	switch {
	case errors.Is(werr, db.ErrWriteTxBegin):
		if !rt.ShuttingDown() {
			rt.ClearExplicitRetire(guard, token)
		}
		return RetireStorage
	case errors.Is(werr, db.ErrWriteTxRollback):
		return RetireUnconfirmed
	case actionErr == errShutdown:
		return RetireBusy
	case actionErr != nil:
		if !rt.ShuttingDown() && !rt.ClearExplicitRetire(guard, token) {
			return RetireUnconfirmed
		}
		return actionErr
	}
	rt.race("api_fresh_commit_polled", target.SessionID)
	commitFailed := werr != nil
	if !commitFailed && n.deps.Hooks.RetireLostAck != nil && n.deps.Hooks.RetireLostAck(target.SessionID) {
		commitFailed = true
	}
	if commitFailed {
		rt.race("api_fresh_before_readback", target.SessionID)
		var exists bool
		ok, err := false, error(nil)
		if rerr := n.deps.Store.Read(func(q db.CoreConn) error {
			ok, err = scanRow(ctx, q, sqlSessionExists, []any{target.SessionID}, &exists)
			return nil
		}); rerr != nil || err != nil || !ok || exists {
			slog.Warn("API session retirement unconfirmed", "reason", "api_explicit_retire_commit_unconfirmed")
			return RetireUnconfirmed
		}
	}
	rt.race("api_fresh_after_commit", target.SessionID)
	if !rt.FinishExplicitRetire(guard, token) {
		return RetireUnconfirmed
	}
	return nil
}
