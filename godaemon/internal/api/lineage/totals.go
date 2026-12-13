package lineage

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

type SessionTotals interface {
	RecordSessionTotal(sessionID string, total promptcache.CodexTotalUsage)
}

var rolloutFiles ports.LocalFS = localfs.New()

var sessionTotals atomic.Pointer[SessionTotals]

func SetSessionTotals(s SessionTotals) {
	if s == nil {
		sessionTotals.Store(nil)
		return
	}
	sessionTotals.Store(&s)
}

func recordSessionTotal(sessionID string, total promptcache.CodexTotalUsage) {
	if s := sessionTotals.Load(); s != nil {
		(*s).RecordSessionTotal(sessionID, total)
	}
}

type TokenWriter struct{ RW *sql.DB }

func (w TokenWriter) RecordRolloutTokens(ctx context.Context, botID, sessionID string, total promptcache.CodexTotalUsage, contextTokens int64) error {
	return db.WithWriteTx(ctx, w.RW, func(tx *sql.Tx) error {
		var projectID string
		err := tx.QueryRowContext(ctx, "SELECT project_id FROM bots WHERE id = ?", botID).Scan(db.StrictDests(&projectID)...)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = recordRolloutInTx(ctx, tx, projectID, sessionID, usage{total.Input, total.Cached, total.Output}, contextTokens)
		return err
	})
}
