package keepwarm

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

const (
	WorkModeIdleOffSecs            = 7200
	WorkModeCodexSlotCompactTokens = float64(250_000)
	WorkModeCodexHardCompactTokens = float64(270_000)
)

var sqlLastUserActivity = `SELECT MAX(m.created_at) FROM messages m
JOIN conversations c ON c.id = m.conversation_id
JOIN bots b ON b.id = c.bot_id
WHERE b.project_id = ? AND m.role = 'user' AND m.source = 'web' AND m.relay_from IS NULL AND m.keep_warm = 0
AND (m.turn_id IS NULL OR NOT EXISTS (SELECT 1 FROM turns t WHERE t.id = m.turn_id AND (t.queue_class <> 'user' OR ` + db.KeepWarmCridSQL("t.client_request_id") + `)))`

func (s *Service) workModeExpired(ctx context.Context, project *db.Project, now time.Time) (bool, time.Time, error) {
	if project.WorkMode == 0 || project.WorkModeSince == nil {
		return false, time.Time{}, nil
	}
	activity, ok := parseTS(*project.WorkModeSince)
	if !ok {
		return false, time.Time{}, nil
	}
	var last *string
	if err := s.db.DB().QueryRowContext(ctx, sqlLastUserActivity, project.ID).Scan(db.StrictDests(&last)...); err != nil {
		return false, time.Time{}, err
	}
	if last != nil {
		if t, ok := parseTS(*last); ok && t.After(activity) {
			activity = t
		}
	}
	return now.Sub(activity) >= WorkModeIdleOffSecs*time.Second, activity, nil
}

func (s *Service) workModeProjects(ctx context.Context) ([]string, error) {
	rows, err := s.db.DB().QueryContext(ctx, "SELECT id FROM projects WHERE work_mode = 1 AND deleted_at IS NULL AND handed_off_to IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) sweepWorkModeOff(ctx context.Context, now time.Time) {
	if s.workModeOff == nil {
		return
	}
	ids, err := s.workModeProjects(ctx)
	if err != nil {
		slog.Warn("work mode: could not list projects", "error", err)
		return
	}
	for _, id := range ids {
		project, err := db.ProjectByID(ctx, s.db.DB(), id)
		if err != nil || project == nil {
			slog.Warn("work mode: could not read project", "project", id, "error", err)
			continue
		}
		expired, activity, err := s.workModeExpired(ctx, project, now)
		if err != nil {
			slog.Warn("work mode: could not read user activity", "project", id, "error", err)
			continue
		}
		if !expired {
			continue
		}
		if err := s.workModeOff(ctx, id, s.workModeStillDue(id, *project.WorkModeSince, now)); err != nil {
			if !errors.Is(err, errWorkModeNotDue) && s.shouldWarnOffFailure(id, now) {
				slog.Warn("work mode: could not switch off after idle", "project", id, "error", err)
			}
			continue
		}
		s.forgetOffFailure(id)
		slog.Info("work mode: switched off after 2 hours without user activity", "project", id, "last_activity", activity.Format(time.RFC3339))
	}
}

var errWorkModeNotDue = errors.New("work mode is no longer due to switch off")

const workModeOffWarnEvery = time.Hour

func (s *Service) workModeStillDue(id, since string, now time.Time) func(context.Context) error {
	return func(ctx context.Context) error {
		project, err := db.ProjectByID(ctx, s.db.DB(), id)
		if err != nil {
			return err
		}
		if project == nil || project.WorkModeSince == nil || *project.WorkModeSince != since {
			return errWorkModeNotDue
		}
		expired, _, err := s.workModeExpired(ctx, project, now)
		if err != nil {
			return err
		}
		if !expired {
			return errWorkModeNotDue
		}
		return nil
	}
}

func (s *Service) shouldWarnOffFailure(id string, now time.Time) bool {
	s.offWarnMu.Lock()
	defer s.offWarnMu.Unlock()
	if at, ok := s.offWarned[id]; ok && now.Sub(at) < workModeOffWarnEvery {
		return false
	}
	if s.offWarned == nil {
		s.offWarned = map[string]time.Time{}
	}
	s.offWarned[id] = now
	return true
}

func (s *Service) forgetOffFailure(id string) {
	s.offWarnMu.Lock()
	defer s.offWarnMu.Unlock()
	delete(s.offWarned, id)
}

func (s *Service) workModeAdvisor(ctx context.Context, bot db.Bot) (bool, error) {
	if _, hasTTL := cacheclock.TTLSecs(bot.Kind); !hasTTL || bot.IsPrimary != 0 || bot.Role == nil || *bot.Role != "advisor" ||
		(kinds.Harness(bot.Kind) != "claude" && bot.Kind != "codex") {
		return false, nil
	}
	project, err := db.ProjectByID(ctx, s.db.DB(), bot.ProjectID)
	if err != nil || project == nil || project.Mode != "expert" || project.WorkMode == 0 {
		return false, err
	}
	effective, err := runtimepolicy.EffectiveRuntime(ctx, s.db.DB(), &bot)
	if err != nil {
		return false, err
	}
	return effective.KeepWarm == nil || *effective.KeepWarm, nil
}

func (s *Service) planWorkMode(ctx context.Context, bot db.Bot, run db.Run, inFlight, queued bool, now time.Time, tuning runtimepolicy.KeepWarmTuning) (bool, *Plan, error) {
	if on, err := s.workModeAdvisor(ctx, bot); err != nil || !on {
		return false, nil, err
	}
	project, err := db.ProjectByID(ctx, s.db.DB(), bot.ProjectID)
	if err != nil || project == nil {
		return false, nil, err
	}
	if expired, _, err := s.workModeExpired(ctx, project, now); err != nil || expired {
		return expired, nil, err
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
	compactedAt, err := s.latest(ctx, `SELECT MAX(m.created_at) FROM messages m JOIN conversations c ON c.id = m.conversation_id
WHERE c.bot_id = ? AND m.role = 'system' AND `+db.WarmCompactNoteSQL("m.content"), bot.ID)
	if err != nil {
		return false, nil, err
	}
	if receipt, err := s.LastWarmCompactAt(ctx, bot.ID); err != nil {
		return false, nil, err
	} else if receipt != nil && (compactedAt == nil || receipt.After(*compactedAt)) {
		compactedAt = receipt
	}
	if cacheclock.CompactedSince(anchor, last) || cacheclock.AutoCompactedWithoutLaterCall(last) ||
		(bot.Kind == "codex" && last != nil && last.CompactCommand) ||
		(compactedAt != nil && compactedAt.After(anchorT)) {
		return true, nil, nil
	}
	if IsWarmCompactEcho(anchorT, compactedAt) {
		called, err := s.exists(ctx, `SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND t.status IN ('completed','completed_fallback') AND t.created_at > ?
AND COALESCE(t.prompt_text, '') <> '' AND t.prompt_text NOT LIKE '/compact%'
AND (t.client_request_id IS NULL OR NOT `+db.KeepWarmCridSQL("t.client_request_id")+`))`, bot.ID, isoAt(*compactedAt))
		if err != nil || !called {
			return true, nil, err
		}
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
	if ttl < KeepWarmAfterSecs || cacheAge >= ttl {
		return true, nil, nil
	}
	due := min(KeepWarmAfterSecs, ttl-warmCompactTTLMarginSecs)
	afterReached := tuning.CompactAfterSecs != nil && int64(now.Sub(anchorT)/time.Second) >= *tuning.CompactAfterSecs &&
		cacheAge <= ttl-warmCompactTTLMarginSecs
	compactReady := false
	if bot.Kind == "codex" {
		tokens, tokOK := contextTokens(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON)
		slot := afterReached
		if tuning.CompactAfterSecs == nil {
			slot = cacheAge >= due-warmCompactTTLMarginSecs
		}
		compactReady = tokOK && (tokens >= WorkModeCodexHardCompactTokens || (tokens >= WorkModeCodexSlotCompactTokens && slot))
	} else {
		compactReady, err = s.claudeAdvisorCompactDue(ctx, bot, run, last, anchorT, now, tuning, due, cacheAge, ttl, afterReached)
		if err != nil {
			return false, nil, err
		}
	}
	if !compactReady && cacheAge < KeepWarmAfterSecs {
		return true, nil, nil
	}
	usedUp, err := s.quotaUsedUp(ctx, bot, run)
	if err != nil || usedUp {
		return true, nil, err
	}
	ageSecs := int64(now.Sub(anchorT) / time.Second)
	if compactReady {
		return true, &Plan{Step: StepWarmCompact, Anchor: *anchor, AgeSecs: ageSecs, Text: WorkModeKeepWarmText}, nil
	}
	var round int64
	if err := s.db.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND t.status IN ('completed','completed_fallback') AND t.created_at > ? AND `+db.KeepWarmCridSQL("t.client_request_id"),
		bot.ID, *anchor).Scan(db.StrictDests(&round)...); err != nil {
		return false, nil, err
	}
	return true, &Plan{Step: StepKeepWarm, Anchor: *anchor, AgeSecs: ageSecs, Round: round, Text: WorkModeKeepWarmText}, nil
}

func (s *Service) claudeAdvisorCompactDue(ctx context.Context, bot db.Bot, run db.Run, last *cacheclock.LastTurn, anchorT, now time.Time,
	tuning runtimepolicy.KeepWarmTuning, due, cacheAge, ttl int64, afterReached bool) (bool, error) {
	var over bool
	if tuning.MinContextPct != nil {
		pct := contextUsedPct(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON)
		over = pct != nil && *pct > *tuning.MinContextPct
	} else {
		tokens, tokOK := contextTokens(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON)
		over = tokOK && tokens >= HotCompactMinTokens
	}
	if !over || cacheAge > ttl-warmCompactTTLMarginSecs {
		return false, nil
	}
	if tuning.CompactAfterSecs != nil {
		return afterReached, nil
	}
	keptAt, err := s.latest(ctx, `SELECT MAX(t.created_at) FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND `+db.KeepWarmCridSQL("t.client_request_id"), bot.ID)
	if err != nil || keptAt == nil || !keptAt.After(anchorT) || last == nil || last.KeptWarmAt == nil {
		return false, err
	}
	kept, parsed := parseTS(*last.KeptWarmAt)
	if !parsed {
		return false, nil
	}
	age := int64(now.Sub(kept) / time.Second)
	return age >= due-warmCompactTTLMarginSecs && age <= due, nil
}
