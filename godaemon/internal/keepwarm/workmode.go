package keepwarm

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

func (s *Service) workModeAdvisor(ctx context.Context, bot db.Bot) (bool, error) {
	if _, hasTTL := cacheclock.TTLSecs(bot.Kind); !hasTTL || bot.IsPrimary != 0 || bot.Role == nil || *bot.Role != "advisor" ||
		(kinds.Harness(bot.Kind) != "claude" && bot.Kind != "codex") {
		return false, nil
	}
	project, err := db.ProjectByID(ctx, s.db.DB(), bot.ProjectID)
	if err != nil || project == nil || project.WorkMode == 0 {
		return false, err
	}
	effective, err := runtimepolicy.EffectiveRuntime(ctx, s.db.DB(), &bot)
	if err != nil {
		return false, err
	}
	return effective.KeepWarm == nil || *effective.KeepWarm, nil
}

func (s *Service) planWorkMode(ctx context.Context, bot db.Bot, run db.Run, inFlight, queued bool, now time.Time) (bool, *Plan, error) {
	if on, err := s.workModeAdvisor(ctx, bot); err != nil || !on {
		return false, nil, err
	}
	skip, err := s.SkipSince(ctx, bot.ID)
	if err != nil {
		return false, nil, err
	}
	anchor, last, err := s.anchorOf(ctx, bot, run, now)
	if err != nil {
		return false, nil, err
	}
	var anchorT time.Time
	ok := anchor != nil
	if ok {
		anchorT, ok = parseTS(*anchor)
	}
	if skip != nil && (!ok || !anchorT.After(*skip)) {
		return false, nil, nil
	}
	if !ok || !Eligible(bot.Kind, true, run.State, run.AgentStatus, inFlight, queued) {
		return true, nil, nil
	}
	if cacheclock.CompactedSince(anchor, last) || (bot.Kind == "codex" && last != nil && last.CompactCommand) {
		return true, nil, nil
	}
	compactedAt, err := s.LastWarmCompactAt(ctx, bot.ID)
	if err != nil {
		return false, nil, err
	}
	if IsWarmCompactEcho(anchorT, compactedAt) || (compactedAt != nil && compactedAt.After(anchorT)) {
		return true, nil, nil
	}
	ttl, _ := cacheclock.TTLSecs(bot.Kind)
	warmAt := anchorT
	if last != nil && last.KeptWarmAt != nil {
		if kept, ok := parseTS(*last.KeptWarmAt); ok && kept.After(warmAt) {
			warmAt = kept
		}
	}
	cacheAge := int64(now.Sub(warmAt) / time.Second)
	if lineTTL, lineAge, ok := s.statuslineCacheAge(run, anchorT, now); ok {
		ttl = lineTTL
		if warmAt.After(anchorT) {
			cacheAge = min(cacheAge, lineAge)
		} else {
			cacheAge = lineAge
		}
	}
	if ttl < KeepWarmAfterSecs || cacheAge < KeepWarmAfterSecs || cacheAge >= ttl {
		return true, nil, nil
	}
	usedUp, err := s.quotaUsedUp(ctx, bot, run)
	if err != nil || usedUp {
		return true, nil, err
	}
	var round int64
	if err := s.db.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND t.status IN ('completed','completed_fallback') AND t.created_at > ? AND `+db.KeepWarmCridSQL("t.client_request_id"),
		bot.ID, *anchor).Scan(db.StrictDests(&round)...); err != nil {
		return false, nil, err
	}
	return true, &Plan{Step: StepKeepWarm, Anchor: *anchor, AgeSecs: int64(now.Sub(anchorT) / time.Second), Round: round}, nil
}
