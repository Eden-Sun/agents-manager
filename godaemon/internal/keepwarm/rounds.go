package keepwarm

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

const roundsLeadShare = int64(5)

func (s *Service) manualRounds(ctx context.Context, bot db.Bot) (int64, error) {
	project, err := db.ProjectByID(ctx, s.db.DB(), bot.ProjectID)
	if err != nil || project == nil {
		return 0, err
	}
	return runtimepolicy.ManualKeepWarmRounds(project.Mode, &bot), nil
}

func (s *Service) lastWarmCompact(ctx context.Context, botID string) (*time.Time, error) {
	noted, err := s.latest(ctx, `SELECT MAX(m.created_at) FROM messages m JOIN conversations c ON c.id = m.conversation_id
WHERE c.bot_id = ? AND m.role = 'system' AND `+db.WarmCompactNoteSQL("m.content"), botID)
	if err != nil {
		return nil, err
	}
	receipt, err := s.LastWarmCompactAt(ctx, botID)
	if err != nil {
		return nil, err
	}
	if receipt != nil && (noted == nil || receipt.After(*noted)) {
		return receipt, nil
	}
	return noted, nil
}

func (s *Service) planManualRounds(ctx context.Context, bot db.Bot, run db.Run, inFlight, queued bool, now time.Time, tuning runtimepolicy.KeepWarmTuning) (bool, *Plan, error) {
	limit, err := s.manualRounds(ctx, bot)
	if err != nil || limit == 0 {
		return false, nil, err
	}
	if run.State != "running" || run.AgentStatus != "idle" || inFlight || queued {
		return true, nil, nil
	}
	anchor, last, err := s.anchorOf(ctx, bot, run, now)
	if err != nil || anchor == nil {
		return true, nil, err
	}
	anchorT, ok := parseTS(*anchor)
	if !ok {
		return true, nil, nil
	}
	skip, err := s.SkipSince(ctx, bot.ID)
	if err != nil {
		return true, nil, err
	}
	if skip != nil && !anchorT.After(*skip) {
		return false, nil, nil
	}
	compactedAt, err := s.lastWarmCompact(ctx, bot.ID)
	if err != nil {
		return true, nil, err
	}
	if cacheclock.CompactedSince(anchor, last) || cacheclock.AutoCompactedWithoutLaterCall(last) ||
		(bot.Kind == "codex" && last != nil && last.CompactCommand) ||
		(compactedAt != nil && compactedAt.After(anchorT)) {
		return true, nil, nil
	}
	if called, err := s.calledSinceCompactEcho(ctx, bot.ID, anchorT, compactedAt); err != nil || !called {
		return true, nil, err
	}
	used, err := cacheclock.KeepWarmRoundsSince(ctx, s.db.DB(), bot.ID, *anchor)
	if err != nil {
		return true, nil, err
	}
	if used >= limit {
		return false, nil, nil
	}
	ttl, _ := cacheclock.TTLSecs(bot.Kind)
	warmAt := anchorT
	if last != nil && last.KeptWarmAt != nil {
		if t, parsed := parseTS(*last.KeptWarmAt); parsed && t.After(warmAt) {
			warmAt = t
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
	lead := min(warmCompactTTLMarginSecs, ttl/roundsLeadShare)
	if ttl <= lead || cacheAge >= ttl || cacheAge < min(tuning.KeepWarmAfterSecs, ttl-lead) {
		return true, nil, nil
	}
	usedUp, err := s.quotaUsedUp(ctx, bot, run)
	if err != nil || usedUp {
		return true, nil, err
	}
	return true, &Plan{Step: StepKeepWarm, Anchor: *anchor, AgeSecs: int64(now.Sub(anchorT) / time.Second), Round: used, Text: WorkModeKeepWarmText}, nil
}
