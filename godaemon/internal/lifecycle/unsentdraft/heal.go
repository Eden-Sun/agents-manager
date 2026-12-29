package unsentdraft

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	healedMax     = 256
	healSettleMS  = 700
	sqlHealOrigin = "SELECT EXISTS(SELECT 1 FROM turns t WHERE t.id = ? AND (t.origin <> 'web' OR t.queue_class = 'relay' OR EXISTS(SELECT 1 FROM messages m WHERE m.turn_id = t.id AND m.role = 'user' AND m.relay_from IS NOT NULL)))"
	sqlLatestTurn = "SELECT id FROM turns WHERE run_id = ? ORDER BY rowid DESC LIMIT 1"
	sqlInFlight   = "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id = ? AND status = 'in_flight')"
)

func scanDest(ctx context.Context, q db.CoreConn, query string, dest any, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	if err := rows.Scan(dest); err != nil {
		return err
	}
	return rows.Err()
}

func (c *Checker) healedTurn(turn string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.healed[turn]
}

func (c *Checker) markHealed(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.healed) >= healedMax {
		clear(c.healed)
	}
	c.healed[turn] = true
}

func ownPaste(kind, screen string, sent []string) bool {
	for _, p := range sent {
		if composer.HoldsPrompt(kind, screen, p) {
			return true
		}
	}
	text, ok := composer.ComposerTextWhole(kind, screen)
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(text)
	n, folded := foldedChars(trimmed)
	if !folded || trimmed != "[Pasted Content "+strconv.Itoa(n)+" chars]" {
		return false
	}
	for _, p := range sent {
		if utf8.RuneCountInString(p) == n {
			return true
		}
	}
	return false
}

func (c *Checker) stillSameFailed(ctx context.Context, run db.Run, turn db.Turn) (bool, error) {
	var same bool
	err := c.d.DB.Read(func(q db.CoreConn) error {
		now, err := db.Fetch[db.Run](ctx, q, run.ID)
		if err != nil || now == nil {
			return err
		}
		if now.State != "running" || now.AgentStatus != "idle" || !sameStr(now.PaneID, run.PaneID) || !sameStr(now.HerdrSession, run.HerdrSession) {
			return nil
		}
		var latest string
		if err := scanDest(ctx, q, sqlLatestTurn, &latest, run.ID); err != nil || latest != turn.ID {
			return err
		}
		var inFlight bool
		if err := scanDest(ctx, q, sqlInFlight, &inFlight, run.ID); err != nil || inFlight {
			return err
		}
		fresh, err := db.Fetch[db.Turn](ctx, q, turn.ID)
		if err != nil || fresh == nil {
			return err
		}
		same = fresh.Status == "failed" && fresh.Delivery == "unknown" && fresh.DeliveryVerified == 0
		return nil
	})
	return same, err
}

func (c *Checker) HealFailedPaste(ctx context.Context, run db.Run, turn db.Turn) error {
	if c.healedTurn(turn.ID) {
		return nil
	}
	if turn.Status != "failed" || turn.Delivery != "unknown" || turn.DeliveryVerified != 0 {
		return nil
	}
	var bot *db.Bot
	if err := c.d.DB.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil {
		return err
	}
	if bot == nil || kinds.IsAPI(bot.Kind) {
		return nil
	}
	keys := composerdraft.ClearKeysFor(bot.Kind)
	if keys == nil {
		return nil
	}
	sent, err := c.d.Echo(ctx, ports.TurnID(turn.ID))
	if err != nil {
		return err
	}
	if len(sent) == 0 {
		return nil
	}
	var daemonOwn bool
	if err := c.d.DB.Read(func(q db.CoreConn) (err error) {
		return scanDest(ctx, q, sqlHealOrigin, &daemonOwn, turn.ID)
	}); err != nil {
		return err
	}
	if !daemonOwn {
		return nil
	}
	screen, err := c.ReadScreen(ctx, run)
	if err != nil {
		slog.Debug("cannot read the composer in the failed-paste heal; waiting for the next sweep", "bot_id", bot.ID, "turn_id", turn.ID, "error", err)
		return nil
	}
	if composer.BoxStateFor(bot.Kind, screen) != composer.BoxNonEmpty || !ownPaste(bot.Kind, screen, sent) {
		return nil
	}
	client, err := c.d.Host.ClientFor(ctx, run)
	if err != nil {
		return nil
	}
	pane := ""
	if run.PaneID != nil {
		pane = *run.PaneID
	}
	pressed := false
	ran, ferr := c.d.Host.RunIfCurrent(ctx, client.Fence(), func(ctx context.Context) error {
		same, err := c.stillSameFailed(ctx, run, turn)
		if err != nil || !same {
			return err
		}
		screen, rerr := client.ReadComposer(ctx, pane)
		if rerr != nil {
			return nil
		}
		if composer.BoxStateFor(bot.Kind, screen) != composer.BoxNonEmpty || !ownPaste(bot.Kind, screen, sent) {
			return nil
		}
		c.markHealed(turn.ID)
		if err := client.SendKeys(ctx, pane, keys); err != nil {
			return err
		}
		pressed = true
		return nil
	})
	if !ran || !pressed {
		return nil
	}
	if ferr != nil {
		slog.Warn("own failed paste clear attempt", "bot_id", bot.ID, "turn_id", turn.ID, "outcome", "press_failed")
		return nil
	}
	time.Sleep(healSettleMS * time.Millisecond)
	outcome := "not_cleared"
	if screen, rerr := client.ReadComposer(ctx, pane); rerr == nil && composer.BoxStateFor(bot.Kind, screen) == composer.BoxEmpty {
		outcome = "cleared"
	}
	slog.Warn("own failed paste clear attempt", "bot_id", bot.ID, "turn_id", turn.ID, "outcome", outcome)
	return nil
}
