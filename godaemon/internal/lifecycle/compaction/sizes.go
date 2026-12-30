package compaction

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compactnote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	StatuslineSizeWindow = warmCompactWindow
	RolloutSizeWindow    = 24 * time.Hour
)

type Emitter func(ctx context.Context, bot ports.BotID, m db.Message)

func SettleAfter(ctx context.Context, store *db.CoreStore, emit Emitter, bot ports.BotID, after int64, since string) error {
	conv, err := db.EnsureConversationID(ctx, store, string(bot))
	if err != nil {
		return err
	}
	var settled *db.Message
	if err := store.Write(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, content FROM messages WHERE conversation_id = ? AND role = 'system' AND "+
			db.CompactNoteSQL("content")+" AND content LIKE '% →' AND (? = '' OR created_at >= ?)\n"+
			"  ORDER BY created_at DESC, rowid DESC LIMIT 1", conv, since, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		var id, content string
		if !rows.Next() {
			return rows.Err()
		}
		if err := rows.Scan(db.StrictDests(&id, &content)...); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		next, ok := compactnote.Settle(content, after)
		if !ok {
			return nil
		}
		res, err := q.ExecContext(ctx, "UPDATE messages SET content = ?, updated_at = ? WHERE id = ? AND content = ?", next, db.Now(), id, content)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		m, err := db.Fetch[db.Message](ctx, q, id)
		if err != nil {
			return err
		}
		settled = m
		return nil
	}); err != nil {
		return err
	}
	if settled != nil {
		emit(ctx, bot, *settled)
	}
	return nil
}

func SinceWindow(clock ports.Clock, window time.Duration) string {
	if window <= 0 {
		return ""
	}
	return rstime.Time{Instant: clock.Now().Add(-window)}.ISOMillis()
}

func (r Recorder) SettleAfter(ctx context.Context, bot ports.BotID, after int64, window time.Duration) error {
	return SettleAfter(ctx, r.DB, r.Host.EmitMessageAdded, bot, after, SinceWindow(r.Clock, window))
}

func (r Recorder) SettleFromStatusline(ctx context.Context, bot ports.BotID, before, after *string) error {
	prev, okPrev := ContextTokens(before)
	now, okNow := ContextTokens(after)
	if !okPrev || !okNow || now >= prev {
		return nil
	}
	return r.SettleAfter(ctx, bot, now, StatuslineSizeWindow)
}

func ContextTokens(statusJSON *string) (int64, bool) {
	if statusJSON == nil {
		return 0, false
	}
	var v struct {
		ContextWindow struct {
			Total int64 `json:"total_input_tokens"`
		} `json:"context_window"`
	}
	if err := json.Unmarshal([]byte(*statusJSON), &v); err != nil || v.ContextWindow.Total <= 0 {
		return 0, false
	}
	return v.ContextWindow.Total, true
}
