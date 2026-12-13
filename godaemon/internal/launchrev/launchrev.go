package launchrev

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	StampSQL            = "UPDATE runs SET launch_rev = ? WHERE id = ?"
	StampLiveSQL        = "UPDATE runs SET launch_rev = live_rev, live_rev = NULL WHERE id = ? AND live_rev IS NOT NULL"
	RunExistsSQL        = "SELECT EXISTS(SELECT 1 FROM runs WHERE id = ?)"
	fnvOffset    uint64 = 0xcbf29ce484222325
	fnvPrime     uint64 = 0x100000001b3
)

func FNV1a64(s string) uint64 {
	h := fnvOffset
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime
	}
	return h
}

func env(bot db.Bot) map[string]string {
	out := map[string]string{}
	if err := serdejson.UnmarshalString(bot.EnvJSON, &out); err != nil || out == nil {
		return map[string]string{}
	}
	return out
}

func Canon(bot db.Bot) string {
	s, err := serdejson.MarshalString([]any{
		bot.Model, bot.Effort, bot.Fast, bot.Persona, nil, bot.ArgsJSON, bot.Identity, env(bot), bot.InjectHooks, bot.AutoApprove,
	})
	if err != nil {
		return ""
	}
	return s
}

func Of(bot db.Bot) string { return fmt.Sprintf("%016x", FNV1a64(Canon(bot))) }

func IsStale(bot db.Bot, run db.Run) bool {
	current := Of(bot)
	if run.LiveRev != nil && *run.LiveRev == current {
		return false
	}
	return run.LaunchRev != nil && *run.LaunchRev != current
}

func one(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func Stamp(ctx context.Context, q db.CoreConn, runID, rev string) error {
	ok, err := one(q.ExecContext(ctx, StampSQL, rev, runID))
	if err != nil {
		return err
	}
	if !ok {
		return sql.ErrNoRows
	}
	return nil
}

func StampLiveRevision(ctx context.Context, q db.CoreConn, runID string) (bool, error) {
	ok, err := one(q.ExecContext(ctx, StampLiveSQL, runID))
	if err != nil || ok {
		return ok, err
	}
	rows, err := q.QueryContext(ctx, RunExistsSQL, runID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var exists int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&exists)...); err != nil {
			return false, err
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if exists == 0 {
		return false, sql.ErrNoRows
	}
	return false, nil
}

func StampIfMissing(ctx context.Context, q db.CoreConn, run db.Run, before db.Bot) error {
	if run.LaunchRev != nil {
		return nil
	}
	return Stamp(ctx, q, run.ID, Of(before))
}
