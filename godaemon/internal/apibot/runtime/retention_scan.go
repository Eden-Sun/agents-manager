package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlHasAPIBots = "SELECT EXISTS(SELECT 1 FROM bots WHERE kind IN " + kinds.APISQLList + ")"

var errRetentionDeferred = errors.New("api retention deferred")

func HasAPIBots(ctx context.Context, store *db.CoreStore) (bool, error) {
	return scalarExists(ctx, store, sqlHasAPIBots)
}

type retentionScan struct {
	Runtime *Runtime
	Store   *db.CoreStore
	Locks   ports.BotLock
}

func RetentionScanOnce(ctx context.Context, rt *Runtime, store *db.CoreStore, locks ports.BotLock) error {
	return retentionScan{Runtime: rt, Store: store, Locks: locks}.scanOnce(ctx)
}

func (s retentionScan) scanOnce(ctx context.Context) error {
	rt := s.Runtime
	if !rt.Ready() || rt.ShuttingDown() {
		return nil
	}
	exists, err := HasAPIBots(ctx, s.Store)
	if err != nil || !exists {
		return err
	}
	at := db.Now()
	var after *db.SessionCursor
	for {
		page, err := db.APIBotRetentionCandidates(ctx, s.Store, after, at)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		last := page[len(page)-1]
		after = &db.SessionCursor{BotID: last.BotID, ID: last.ID}
		for _, c := range page {
			if rt.ShuttingDown() {
				return nil
			}
			if c.OwnerRunID == nil {
				has, err := scalarExists(ctx, s.Store, sqlHasReceipt, c.ID)
				if err != nil {
					return err
				}
				reason := "api_retention_no_receipt"
				if has {
					reason = "api_retention_inconsistent"
				}
				slog.Info("API retention deferred", "reason", reason)
				continue
			}
			if stopped, err := s.retire(ctx, c, at); err != nil || stopped {
				return err
			}
		}
		if len(page) < 64 {
			return nil
		}
	}
}

func (s retentionScan) retire(ctx context.Context, c db.SessionRow, at string) (stopped bool, err error) {
	rt := s.Runtime
	merged, cancel := rt.withShutdown(ctx)
	lock, err := s.Locks.LockBot(merged, c.BotID)
	cancel()
	if err != nil {
		if rt.ShuttingDown() {
			return true, nil
		}
		return false, err
	}
	defer lock.Unlock()
	guard, err := rt.RetentionGuard(ctx, RunKey{BotID: c.BotID, RunID: *c.OwnerRunID})
	if err != nil {
		slog.Info("API retention deferred", "reason", "api_retention_busy")
		return false, nil
	}
	defer guard.Release()
	rt.race("api_retention_before_tx", *c.OwnerRunID)
	err = s.Store.Write(ctx, func(q db.CoreConn) error {
		if reason := RetentionProve(ctx, q, c); reason != "" {
			slog.Info("API retention deferred", "reason", reason)
			return errRetentionDeferred
		}
		deleted, err := db.RetentionDeleteOn(ctx, q, c, at)
		if err != nil {
			return err
		}
		if !deleted {
			slog.Info("API retention deferred", "reason", "api_retention_inconsistent")
			return errRetentionDeferred
		}
		return nil
	})
	if errors.Is(err, errRetentionDeferred) {
		return false, nil
	}
	return false, err
}

const RetentionInterval = time.Hour

func RetentionScanLogged(ctx context.Context, rt *Runtime, store *db.CoreStore, locks ports.BotLock) {
	if RetentionScanOnce(ctx, rt, store, locks) != nil {
		slog.Warn("API retention deferred", "reason", "api_retention_storage")
	}
}

func RetentionTicker(rt *Runtime, store *db.CoreStore, locks ports.BotLock, every time.Duration) func(context.Context) {
	return func(ctx context.Context) {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				RetentionScanLogged(ctx, rt, store, locks)
			}
		}
	}
}
