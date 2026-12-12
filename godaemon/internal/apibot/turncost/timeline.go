package turncost

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/timeline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	sqlTimelineTurn       = `SELECT t.id, t.status, t.created_at, t.completed_at, t.start_error, b.model, b.fast, t.cache_ttl_secs FROM turns t JOIN conversations c ON c.id = t.conversation_id JOIN bots b ON b.id = c.bot_id WHERE b.id = ? AND t.id = ?`
	sqlTimelineAttempts   = `SELECT id, session_id, ordinal, requested_speed, actual_speed, state, usage_json, reserved_microusd, estimated_microusd, created_at, finished_at FROM api_bot_attempts WHERE bot_id = ? AND turn_id = ? ORDER BY ordinal ASC, created_at ASC`
	sqlTimelineCheckpoint = `SELECT checkpoint_json FROM api_bot_sessions WHERE id = ? AND bot_id = ?`
)

func TurnTimeline(ctx context.Context, q Queryer, botID, turnID string) (map[string]any, error) {
	turn, err := loadTurn(ctx, q, botID, turnID)
	if err != nil || turn == nil {
		return nil, err
	}
	return timeline.Build(*turn, openAIPrice), nil
}

func loadTurn(ctx context.Context, q Queryer, botID, turnID string) (*timeline.Turn, error) {
	turn, err := queryOptional(ctx, q, sqlTimelineTurn, []any{botID, turnID}, func(r *row) timeline.Turn {
		return timeline.Turn{
			BotID: botID, TurnID: r.str(), Status: r.str(), CreatedAt: r.str(), CompletedAt: r.optStr(), StartError: r.optStr(),
			Model: r.str(), BotFast: r.boolean(), CacheTTLSecs: r.i64(),
		}
	})
	if err != nil || turn == nil {
		return nil, err
	}
	turn.Attempts, err = queryAll(ctx, q, sqlTimelineAttempts, []any{botID, turnID}, func(r *row) timeline.Attempt {
		return timeline.Attempt{
			ID: r.str(), SessionID: r.optStr(), Ordinal: r.i64(), RequestedSpeed: r.str(), ActualSpeed: r.optStr(), State: r.str(),
			UsageRaw: r.optStr(), ReservedMicro: r.i64(), EstimatedMicro: r.optI64(), CreatedAt: r.str(), FinishedAt: r.optStr(),
		}
	})
	if err != nil {
		return nil, err
	}
	if len(turn.Attempts) > 0 && turn.Attempts[0].SessionID != nil {
		raw, err := queryOptional(ctx, q, sqlTimelineCheckpoint, []any{*turn.Attempts[0].SessionID, botID}, (*row).str)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			if v, err := serdejson.DecodeAny(*raw); err == nil {
				turn.Checkpoint = v
			}
		}
	}
	if turn.CompletedAt != nil {
		turn.DurationMS = timeline.DurationMS(*turn.CompletedAt, turn.CreatedAt)
	}
	return turn, nil
}

func openAIPrice(model string) (timeline.OpenAIPrice, bool) {
	t, ok := openai.FindPriceTable(model)
	if !ok {
		return timeline.OpenAIPrice{}, false
	}
	return timeline.OpenAIPrice{Input: t.Input, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Output, LongContextOver: t.LongContextOver}, true
}
