package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/turncost"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type APIUsagePorts struct {
	Config interface {
		Get() (config.Config, error)
	}
	Stuck interface {
		DetectStuck(ctx context.Context, botID string) *runner.StuckInfo
	}
}

func init() {
	deps.RouteGroup("/api/bots/{id}/api-usage", Group, deps.UserOnly, ready(apiUsageRoute))
	deps.RouteGroup("/api/bots/{id}/turns/{turn_id}/api-timeline", Group, deps.UserOnly, ready(apiTimelineRoute))
}

func apiUsageRoute(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.apiUsage(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func apiTimelineRoute(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.apiTimeline(r.Context(), r.PathValue("id"), r.PathValue("turn_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (rt *Runtime) usageBot(ctx context.Context, id string) (*db.Bot, error) {
	bot, err := rt.liveBot(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil {
		return nil, notFound("bot")
	}
	return bot, nil
}

func (rt *Runtime) apiUsage(ctx context.Context, id string) (map[string]any, error) {
	bot, err := rt.usageBot(ctx, id)
	if err != nil {
		return nil, err
	}
	if !kinds.IsAPI(bot.Kind) {
		return nil, badValue(map[string]any{"error": "bad_request", "reason": "not_api_bot"})
	}
	if rt.APIUsage.Config == nil {
		return nil, notWired("api_usage_config")
	}
	if rt.APIUsage.Stuck == nil {
		return nil, notWired("api_usage_stuck")
	}
	var out map[string]any
	if err := rt.Store.Read(func(q db.CoreConn) error {
		out, err = rt.apiUsageBody(ctx, q, *bot)
		return err
	}); err != nil {
		return nil, up(err)
	}
	return out, nil
}

func (rt *Runtime) apiUsageBody(ctx context.Context, q turncost.Queryer, bot db.Bot) (map[string]any, error) {
	totals, err := turncost.UsageTotals(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	last, err := turncost.LastRequest(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	contextTokens, err := turncost.LastContextTokens(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	cfg, err := rt.APIUsage.Config.Get()
	if err != nil {
		return nil, err
	}
	limits := cfg.ClaudeAPI.APIBot
	maxCalls, turnTimeout := limits.MaxAPICallsPerTurn, limits.TurnTimeoutSecs
	var compactAt any
	if bot.Kind == kinds.OpenAIAPI {
		maxCalls, turnTimeout = cfg.OpenAIAPI.APIBot.MaxAPICallsPerTurn, cfg.OpenAIAPI.APIBot.TurnTimeoutSecs
	} else if limits.CompactAtInputTokens > 0 {
		compactAt = limits.CompactAtInputTokens
	}
	var stuck any
	if s := rt.APIUsage.Stuck.DetectStuck(ctx, bot.ID); s != nil {
		stuck = map[string]any{"reason": s.Reason, "message": s.Message}
	}
	turns, err := turncost.RecentTurns(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	for _, t := range turns {
		t["max_calls"] = maxCalls
		t["turn_timeout_secs"] = turnTimeout
	}
	cache, err := turncost.CacheInfo(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"bot_id":         bot.ID,
		"attempts":       map[string]any{"total": totals.Total, "recorded": totals.Recorded, "reserved": totals.Reserved, "unknown": totals.Unknown, "failed": totals.Failed},
		"cost_microusd":  map[string]any{"recorded": totals.RecordedMicro, "reserved": totals.ReservedMicro, "unknown": totals.UnknownMicro},
		"tokens":         map[string]any{"input": totals.Input, "output": totals.OutputTotal, "cache_read": totals.CacheRead, "cache_creation": totals.CacheCreation},
		"cache_hit_rate": totals.HitRate(),
		"last":           last,
		"context":        map[string]any{"tokens": contextTokens, "compact_at": compactAt},
		"cache":          cache,
		"turns":          turns,
		"stuck":          stuck,
	}, nil
}

func (rt *Runtime) apiTimeline(ctx context.Context, id, turnID string) (map[string]any, error) {
	bot, err := rt.usageBot(ctx, id)
	if err != nil {
		return nil, err
	}
	if !kinds.IsAPI(bot.Kind) {
		return nil, bad("only claude-api bots have api timeline")
	}
	var out map[string]any
	if err := rt.Store.Read(func(q db.CoreConn) error {
		out, err = turncost.TurnTimeline(ctx, q, id, turnID)
		return err
	}); err != nil {
		return nil, up(err)
	}
	if out == nil {
		return nil, notFound("turn")
	}
	return out, nil
}
