package composerdraft

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s Service) PlannedAuthorityMatches(ctx context.Context, run db.Run, proof *delivery.Proof) bool {
	if s.Store == nil {
		return false
	}
	var current *db.Run
	if err := s.Store.Read(func(q db.CoreConn) (err error) {
		current, err = db.ActiveRun(ctx, q, run.BotID)
		return err
	}); err != nil || current == nil {
		return false
	}
	same := current.ID == run.ID && current.State == "running" && eqPtr(current.PaneID, run.PaneID) &&
		eqPtr(current.HerdrSession, run.HerdrSession) && eqPtr(current.NativeSessionID, run.NativeSessionID) &&
		eqPtr(current.TranscriptPath, run.TranscriptPath)
	if !same {
		return false
	}
	if proof == nil {
		return true
	}
	return delivery.SameSession(ctx, s.Store, run.ID, *proof) == delivery.SessionSame
}

func (s Service) sleep(ctx context.Context, ms int) {
	if s.Clock != nil {
		_ = s.Clock.Sleep(ctx, time.Duration(ms)*time.Millisecond)
	}
}

func (s Service) Clear(ctx context.Context, p Pane, run db.Run, bot db.Bot, expectToken string, busy bool) error {
	keys := clearKeys(bot.Kind)
	if keys == nil {
		return Refusal("draft_clear_unsupported", run, false, bot.Kind, nil)
	}
	if busy {
		return ports.NewLcConflict("draft_clear_while_busy", map[string]any{"run_id": run.ID, "retryable": true, "sent": false})
	}
	pane, ok := PaneOf(run)
	if !ok {
		return Refusal("draft_gone", run, true, bot.Kind, nil)
	}
	state, now, authorized, err := s.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return Unreadable(run)
	}
	switch state {
	case composer.BoxEmpty:
		return Refusal("draft_gone", run, true, bot.Kind, nil)
	case composer.BoxUnready:
		return s.notAComposer(bot.Kind, run, authorized)
	case composer.BoxNonEmpty:
	}
	if !sameDraftPtr(expectToken, run.ID, pane, now) {
		return Refusal("draft_changed", run, true, bot.Kind, now)
	}
	s.race("draft_before_clear_key", bot.ID)
	freshState, fresh, freshRead, err := s.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return Unreadable(run)
	}
	if freshState == composer.BoxUnready {
		return s.notAComposer(bot.Kind, run, freshRead)
	}
	unchanged := freshState == composer.BoxNonEmpty && SameSnapshot(bot.Kind, authorized, freshRead) &&
		sameDraftPtr(expectToken, run.ID, pane, fresh)
	sameRun := s.PlannedAuthorityMatches(ctx, run, nil)
	if !unchanged || !sameRun {
		return Refusal("draft_changed", run, true, bot.Kind, fresh)
	}
	if err := p.SendKeys(ctx, pane, keys); err != nil {
		slog.Warn("herdr refused the key that clears the composer; not typing", "run", run.ID, "bot", bot.Name, "error", err)
		return Refusal("draft_uncleared", run, false, bot.Kind, now)
	}
	s.race("draft_after_clear_key", bot.ID)
	s.sleep(ctx, clearSettleMS)
	after, left, _, err := s.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return Refusal("draft_uncleared", run, false, bot.Kind, nil)
	}
	if after == composer.BoxEmpty {
		slog.Info("cleared the draft the user confirmed; the composer reads empty", "run", run.ID, "bot", bot.Name)
		return nil
	}
	slog.Warn("the composer is not empty after clearing; not typing", "run", run.ID, "bot", bot.Name)
	return Refusal("draft_uncleared", run, false, bot.Kind, left)
}
