package keepwarm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compactnote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

type Deps struct {
	DB          ports.DBContext
	Turns       ports.TurnControl
	Messages    ports.SystemMessageWriter
	Events      ports.EventSink
	Clock       ports.Clock
	Windows     *Windows
	Ledger      *cacheclock.Clock
	Quota       QuotaGate
	WorkModeOff func(ctx context.Context, projectID string, stillDue func(context.Context) error) error
}

type QuotaGate interface {
	QuotaUsedUp(ctx context.Context, bot db.Bot, run db.Run) (bool, error)
}

type Service struct {
	db          ports.DBContext
	turns       ports.TurnControl
	messages    ports.SystemMessageWriter
	events      ports.EventSink
	clock       ports.Clock
	windows     *Windows
	ledger      *cacheclock.Clock
	quota       QuotaGate
	workModeOff func(ctx context.Context, projectID string, stillDue func(context.Context) error) error
	offWarnMu   sync.Mutex
	offWarned   map[string]time.Time
}

func New(d Deps) *Service {
	return &Service{
		db: d.DB, turns: d.Turns, messages: d.Messages, events: d.Events, clock: d.Clock,
		windows: d.Windows, ledger: d.Ledger, quota: d.Quota, workModeOff: d.WorkModeOff,
	}
}

type Plan struct {
	Step    Step
	Anchor  string
	AgeSecs int64
	Round   int64
	Text    string
}

func (s *Service) anchorOf(ctx context.Context, bot db.Bot, run db.Run, now time.Time) (*string, *cacheclock.LastTurn, error) {
	last, err := cacheclock.LastTurnForBot(ctx, s.db.DB(), bot.ID)
	if err != nil {
		return nil, nil, err
	}
	anchor := cacheclock.Derive(bot.Kind, &run.AgentStatus, run.AgentStatusSince, last, s.ledger.StatuslineAt(run.ID), isoAt(now))
	return anchor, last, nil
}

func (s *Service) statuslineCacheAge(run db.Run, anchor, now time.Time) (ttl, age int64, ok bool) {
	if _, measured := measuredStatus(run.StatusJSON); !measured {
		return 0, 0, false
	}
	at := s.ledger.StatuslineReceivedAt(run.ID)
	if at == nil {
		return 0, 0, false
	}
	received, parsed := parseTS(*at)
	if !parsed || received.Before(anchor) {
		return 0, 0, false
	}
	reading := promptcache.FromStatusline(*run.StatusJSON)
	ttl, hasTTL := reading["ttl_secs"].(int64)
	expiresAt, hasExpiry := reading["expires_at"].(int64)
	warm, hasWarm := reading["warm"].(bool)
	if !hasTTL || ttl <= 0 || !hasExpiry || !hasWarm {
		return 0, 0, false
	}
	remaining := expiresAt - now.Unix()
	if !warm || remaining <= 0 {
		return ttl, ttl, true
	}
	return ttl, max(ttl-remaining, 0), true
}

func (s *Service) planAgyContextCompact(ctx context.Context, bot db.Bot, run db.Run, inFlight, queued bool, contextTokens *uint32) (*Plan, error) {
	if bot.Kind != "agy" || run.State != "running" || run.AgentStatus != "idle" || inFlight || queued {
		return nil, nil
	}
	if contextTokens == nil || *contextTokens == 0 {
		return nil, nil
	}
	used, ok := ContextUsedTokens(run.StatusJSON)
	if !ok || used < *contextTokens {
		return nil, nil
	}
	last := run.ID
	err := s.db.DB().QueryRowContext(ctx, `SELECT id FROM turns WHERE run_id = ? AND status IN ('completed','completed_fallback')
AND (client_request_id IS NULL OR NOT `+db.KeepWarmCridSQL("client_request_id")+`)
AND COALESCE(prompt_text, '') <> '' AND prompt_text NOT LIKE '/compact%'
ORDER BY created_at DESC, rowid DESC LIMIT 1`, run.ID).Scan(db.StrictDests(&last)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	anchor := fmt.Sprintf("%s%s:%s", agyCtxAnchorPrefix, run.ID, last)
	done, err := s.exists(ctx, "SELECT EXISTS(SELECT 1 FROM primary_cache_actions WHERE bot_id = ? AND anchor = ? AND kind = 'warm_compact')", bot.ID, anchor)
	if err != nil {
		return nil, err
	}
	step := StepWarmCompact
	if done {
		step = StepWait
	}
	return &Plan{Step: step, Anchor: anchor}, nil
}

func (s *Service) Plan(ctx context.Context, bot db.Bot, run db.Run, now time.Time) (*Plan, error) {
	inFlight, err := s.hasInFlightTurn(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	queuedTurn, err := db.QueuedTurnForBot(ctx, s.db.DB(), bot.ID)
	if err != nil {
		return nil, err
	}
	queued := queuedTurn != nil
	effective, err := runtimepolicy.EffectiveRuntime(ctx, s.db.DB(), &bot)
	if err != nil {
		return nil, err
	}
	if overflow, err := s.planAgyContextCompact(ctx, bot, run, inFlight, queued, effective.ContextTokens); err != nil || overflow != nil {
		return overflow, err
	}
	tuning := effective.KeepWarmTuning(KeepWarmAfterSecs)
	if handled, plan, err := s.planWorkMode(ctx, bot, run, inFlight, queued, now, tuning); err != nil || handled {
		return plan, err
	}
	if handled, plan, err := s.planManualRounds(ctx, bot, run, inFlight, queued, now, tuning); err != nil || handled {
		return plan, err
	}
	target := bot.IsPrimary != 0
	if tuning.Enabled != nil {
		target = *tuning.Enabled
	}
	idleOnly := idleCompactOnly(bot)
	target = target || idleOnly
	if !Eligible(bot.Kind, target, run.State, run.AgentStatus, inFlight, queued) {
		return nil, nil
	}
	anchor, last, err := s.anchorOf(ctx, bot, run, now)
	if err != nil || anchor == nil {
		return nil, err
	}
	anchorT, ok := parseTS(*anchor)
	if !ok {
		return nil, nil
	}
	age := int64(now.Sub(anchorT) / time.Second)
	plan := func(step Step) *Plan { return &Plan{Step: step, Anchor: *anchor, AgeSecs: age, Text: KeepWarmText} }
	if cacheclock.CompactedSince(anchor, last) || (bot.Kind == "codex" && last != nil && last.CompactCommand) {
		return plan(StepWait), nil
	}
	skip, err := s.SkipSince(ctx, bot.ID)
	if err != nil {
		return nil, err
	}
	frozen := idleOnly || (skip != nil && !anchorT.After(*skip))
	inferredTTL, hasTTL := cacheclock.TTLSecs(bot.Kind)
	firstLook := tuning.KeepWarmAfterSecs
	if frozen {
		firstLook = inferredTTL - FrozenCompactLeadSecs
	}
	if !hasTTL || age < firstLook || (frozen && bot.Kind == "agy") {
		return nil, nil
	}
	ttl, cacheAge, ok := s.statuslineCacheAge(run, anchorT, now)
	if !ok {
		warmAt := anchorT
		if last != nil && last.KeptWarmAt != nil {
			if kept, ok := parseTS(*last.KeptWarmAt); ok && kept.After(warmAt) {
				warmAt = kept
			}
		}
		ttl, cacheAge = inferredTTL, int64(now.Sub(warmAt)/time.Second)
	}
	if ttl < KeepWarmAfterSecs {
		return nil, nil
	}
	keptAt, err := s.latest(ctx, `SELECT MAX(t.created_at) FROM turns t JOIN conversations c ON c.id = t.conversation_id
WHERE c.bot_id = ? AND `+db.KeepWarmCridSQL("t.client_request_id"), bot.ID)
	if err != nil {
		return nil, err
	}
	lastCompact, err := s.latest(ctx, `SELECT MAX(m.created_at) FROM messages m JOIN conversations c ON c.id = m.conversation_id
WHERE c.bot_id = ? AND m.role = 'system' AND `+db.WarmCompactNoteSQL("m.content"), bot.ID)
	if err != nil {
		return nil, err
	}
	receipt, err := s.LastWarmCompactAt(ctx, bot.ID)
	if err != nil {
		return nil, err
	}
	if receipt != nil && (lastCompact == nil || receipt.After(*lastCompact)) {
		lastCompact = receipt
	}
	if called, err := s.calledSinceCompactEcho(ctx, bot.ID, anchorT, lastCompact); err != nil || !called {
		return nil, err
	}
	compacted := lastCompact != nil && lastCompact.After(anchorT)
	minPct := tuning.MinContextPct
	if idleOnly {
		minPct = nil
	} else if frozen && minPct == nil {
		if p, ok := WarmCompactMinContextPct(bot.Kind); ok {
			minPct = &p
		}
	}
	var over bool
	if minPct != nil {
		pct := contextUsedPct(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON)
		over = pct != nil && *pct > *minPct
	} else {
		tokens, ok := contextTokens(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON)
		over = ok && tokens >= HotCompactMinTokens
	}
	if frozen {
		step := DecideFrozen(cacheAge, ttl, compacted, over)
		if step == StepWarmCompact && idleOnly {
			usedUp, err := s.quotaUsedUp(ctx, bot, run)
			if err != nil {
				return nil, err
			}
			if usedUp {
				step = StepWait
			}
		}
		return plan(step), nil
	}
	var keptAge *int64
	if keptAt != nil && keptAt.After(anchorT) && last != nil && last.KeptWarmAt != nil {
		if k, ok := parseTS(*last.KeptWarmAt); ok {
			secs := int64(now.Sub(k) / time.Second)
			keptAge = &secs
		}
	}
	return plan(DecideStep(PlanInputs{
		AgeSecs: age, CacheAgeSecs: cacheAge, KeptAgeSecs: keptAge, TTLSecs: ttl,
		CompactedSinceAnchor: compacted, ContextOver: over, KeepWarmAfterSecs: tuning.KeepWarmAfterSecs,
	}, CompactRule{AnchoredAfterSecs: tuning.CompactAfterSecs})), nil
}

func (s *Service) quotaUsedUp(ctx context.Context, bot db.Bot, run db.Run) (bool, error) {
	if s.quota == nil {
		return false, errors.New("the quota gate is not wired")
	}
	return s.quota.QuotaUsedUp(ctx, bot, run)
}

func (s *Service) hasInFlightTurn(ctx context.Context, runID string) (bool, error) {
	turn, err := db.InFlightTurn(ctx, s.db.DB(), runID)
	return turn != nil, err
}

func (s *Service) SettleSkip(ctx context.Context, bot db.Bot, run db.Run, now time.Time) {
	since, err := s.SkipSince(ctx, bot.ID)
	if err != nil || since == nil || s.windows.WindowOpen(run.ID) {
		return
	}
	anchor, last, err := s.anchorOf(ctx, bot, run, now)
	if err != nil || anchor == nil || (bot.Kind == "codex" && last != nil && last.CompactCommand) {
		return
	}
	anchorT, ok := parseTS(*anchor)
	if !ok {
		return
	}
	lastCompact, err := s.LastWarmCompactAt(ctx, bot.ID)
	if err != nil {
		lastCompact = nil
	}
	if !IsWarmCompactEcho(anchorT, lastCompact) && anchorT.After(*since) {
		s.clearSkip(ctx, bot.ID)
	}
}

func (s *Service) clearSkip(ctx context.Context, botID string) {
	changed, err := s.SetSkip(ctx, botID, false)
	if err != nil {
		slog.Warn("keep-warm skip: could not clear after activity", "bot_id", botID, "error", err)
		return
	}
	if changed {
		s.publishStatus(ctx, botID)
	}
}

func (s *Service) publishStatus(ctx context.Context, botID string) {
	if err := s.events.BotStatusChanged(ctx, ports.BotID(botID)); err != nil {
		slog.Warn("keep-warm skip: could not publish status", "bot_id", botID, "error", err)
	}
}

func (s *Service) NotePrompt(ctx context.Context, botID, clientRequestID string) {
	if !db.IsKeepWarmCrid(clientRequestID) {
		s.clearSkip(ctx, botID)
	}
}

func (s *Service) SkipRoute(ctx context.Context, botID string, skip bool) (bool, error) {
	upstream := func(err error) error {
		return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	bot, err := db.Fetch[db.Bot](ctx, s.db.DB(), botID)
	if err != nil {
		return false, upstream(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return false, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	warmed, err := s.workModeAdvisor(ctx, *bot)
	if err != nil {
		return false, upstream(err)
	}
	if !warmed {
		rounds, err := s.manualRounds(ctx, *bot)
		if err != nil {
			return false, upstream(err)
		}
		warmed = rounds > 0
	}
	if warmed {
		run, err := db.ActiveRun(ctx, s.db.DB(), bot.ID)
		if err != nil {
			return false, upstream(err)
		}
		warmed = run != nil && run.State == "running"
	}
	if !warmed && (bot.IsPrimary == 0 || (kinds.Harness(bot.Kind) != "claude" && bot.Kind != "codex")) {
		return false, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
			"error":   "not_primary",
			"message": "keep-warm only applies to a primary claude or codex bot, a running claude or codex advisor of a project in work mode, or a running claude or codex bot with keep_warm_rounds in a non-expert project",
		}}
	}
	changed, err := s.SetSkip(ctx, botID, skip)
	if err != nil {
		return false, upstream(err)
	}
	if changed {
		s.publishStatus(ctx, botID)
	}
	return skip, nil
}

func (s *Service) writeNote(ctx context.Context, bot db.Bot, anchor string, ageMin, before int64) {
	exists, err := s.hasWarmCompactNote(ctx, bot, anchor, ageMin)
	if err != nil {
		slog.Warn("primary keep-warm: could not check if compaction note exists; proceeding to write", "bot", bot.Name, "error", err)
	}
	if !exists || err != nil {
		key := WarmCompactNoteID(bot.ID, anchor)
		if err := s.messages.AppendSystemMessageIdempotent(ctx, ports.BotID(bot.ID), compactnote.WithSize(noteFor(bot, ageMin), before, 0), &key); err != nil {
			slog.Warn("primary keep-warm: compaction note still not written; will retry", "bot", bot.Name, "error", err)
			return
		}
	}
	if err := s.markNoteWritten(ctx, bot.ID, anchor); err != nil {
		slog.Warn("primary keep-warm: could not mark the compaction note written", "bot", bot.Name, "error", err)
	}
}

func (s *Service) retryPendingNotes(ctx context.Context, bot db.Bot) {
	pending, err := s.pendingNotes(ctx, bot.ID)
	if err != nil {
		slog.Warn("primary keep-warm: could not read pending compaction notes", "bot", bot.Name, "error", err)
		return
	}
	for _, p := range pending {
		s.writeNote(ctx, bot, p.anchor, p.ageMin, 0)
	}
}

func (s *Service) act(ctx context.Context, bot db.Bot, run db.Run, plan Plan) {
	switch plan.Step {
	case StepWait:
	case StepKeepWarm:
		s.sendKeepWarm(ctx, bot, run, plan)
	case StepWarmCompact:
		s.sendWarmCompact(ctx, bot, run, plan)
	}
}

func (s *Service) sendKeepWarm(ctx context.Context, bot db.Bot, run db.Run, plan Plan) {
	s.windows.Open(run.ID)
	crid, runID := KeepWarmCrid(plan.Anchor), ports.RunID(run.ID)
	if plan.Round > 0 {
		crid = fmt.Sprintf("%s:%d", crid, plan.Round)
	}
	turn, err := s.turns.SendPrompt(ctx, ports.PromptRequest{BotID: ports.BotID(bot.ID), Text: plan.Text, ClientRequestID: &crid, ExpectedRunID: &runID})
	if err != nil {
		s.windows.Drop(run.ID)
		slog.Info("primary keep-warm not sent this round; will retry", "bot", bot.Name, "error", err)
		return
	}
	slog.Info("primary keep-warm: sent", "bot", bot.Name, "turn", turn, "age_min", plan.AgeSecs/60)
}

func refusedBeforeTyping(err error) bool {
	var te *ports.TurnError
	if !errors.As(err, &te) {
		return false
	}
	switch te.Kind {
	case ports.TurnBusy, ports.TurnBotNotFound, ports.TurnInvalidRequest, ports.TurnQuotaBlocked:
		return true
	case ports.TurnUnavailable, ports.TurnFailed:
		return false
	}
	return false
}

func (s *Service) sendWarmCompact(ctx context.Context, bot db.Bot, run db.Run, plan Plan) {
	ageMin := plan.AgeSecs / 60
	writeNote := !strings.HasPrefix(plan.Anchor, agyCtxAnchorPrefix)
	claimed, err := s.ClaimWarmCompact(ctx, bot.ID, plan.Anchor, run.ID, ageMin)
	if err != nil {
		slog.Warn("primary cache compaction: could not claim the anchor; not sent", "bot", bot.Name, "error", err)
		return
	}
	if !claimed {
		return
	}
	if !writeNote {
		if err := s.markNoteWritten(ctx, bot.ID, plan.Anchor); err != nil {
			slog.Warn("primary cache compaction: could not mark the note as not needed", "bot", bot.Name, "error", err)
		}
	}
	var before int64
	if tokens, ok := contextTokens(s.ledger.PromptCache(), bot.Kind, run.ID, run.StatusJSON); ok && tokens >= 1 {
		before = int64(tokens)
	}
	s.windows.Open(run.ID)
	runID := ports.RunID(run.ID)
	if err := s.turns.CompactBot(ctx, ports.BotID(bot.ID), &runID); err != nil {
		s.windows.Drop(run.ID)
		if !refusedBeforeTyping(err) {
			slog.Warn("primary cache compaction: result unknown; not retrying this anchor", "bot", bot.Name, "error", err)
			return
		}
		if rerr := s.ReleaseWarmCompact(ctx, bot.ID, plan.Anchor); rerr != nil {
			slog.Warn("could not release the compaction claim", "bot", bot.Name, "error", rerr)
		}
		slog.Info("primary cache compaction not sent this round; will retry", "bot", bot.Name, "error", err)
		return
	}
	slog.Info("primary cache age reached the limit: sent /compact", "bot", bot.Name, "age_min", ageMin)
	if err := s.SettleWarmCompact(ctx, bot.ID, plan.Anchor); err != nil {
		slog.Warn("could not settle the compaction receipt; the claim still blocks a resend", "bot", bot.Name, "error", err)
	}
	if writeNote {
		s.writeNote(ctx, bot, plan.Anchor, ageMin, before)
	}
}

func (s *Service) Sweep(ctx context.Context) {
	work := context.WithoutCancel(ctx)
	now := time.UnixMilli(int64(s.clock.NowUnixMS())).UTC()
	s.sweepWorkModeOff(work, now)
	runs, err := db.AllActiveRuns(work, s.db.DB())
	if err != nil {
		slog.Warn("primary keep-warm: could not list active runs", "error", err)
		return
	}
	for _, run := range runs {
		if run.State != "running" {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		s.sweepRun(work, run, now)
	}
}

func (s *Service) sweepRun(ctx context.Context, run db.Run, now time.Time) {
	bot, err := db.Fetch[db.Bot](ctx, s.db.DB(), run.BotID)
	if err != nil || bot == nil || bot.DeletedAt != nil ||
		(bot.IsPrimary == 0 && bot.Kind != "agy" && bot.Kind != "codex" && bot.RuntimeOverrideJSON == nil && bot.Role == nil) {
		return
	}
	if s.windows.has(run.ID) {
		inFlight, err := s.hasInFlightTurn(ctx, run.ID)
		s.windows.Settle(run.ID, run.AgentStatus == "idle" && (err != nil || !inFlight))
	}
	if kinds.Harness(bot.Kind) == "claude" || bot.Kind == "codex" {
		s.SettleSkip(ctx, *bot, run, now)
		s.retryPendingNotes(ctx, *bot)
	}
	plan, err := s.Plan(ctx, *bot, run, now)
	if err != nil {
		slog.Warn("primary keep-warm: could not read this bot's state", "bot", bot.Name, "error", err)
		return
	}
	if plan != nil && plan.Step != StepWait {
		s.act(ctx, *bot, run, *plan)
	}
}
