package stop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type arrival struct{ turn ports.TurnID }

func (s *Service) InterruptTurn(ctx context.Context, botID ports.BotID, expect *ports.TurnID) error {
	var seen *arrival
	if expect == nil {
		var err error
		if seen, err = s.inFlightAtArrival(ctx, botID); err != nil {
			return err
		}
	}
	s.race("interrupt_after_arrival", botID)
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return up(err)
	}
	defer guard.Unlock()
	ctx = context.WithoutCancel(ctx)
	bot, run, err := s.botAndRun(ctx, botID)
	if err != nil {
		return err
	}
	if kinds.IsAPI(bot.Kind) {
		return s.interruptAPITurn(ctx, botID, *run, expect, seen)
	}
	owed := s.owedTurn(botID)
	settled := s.SettleLocked(ctx, botID, EvidenceNothing)
	inFlight, err := s.inFlight(ctx, run.ID)
	if err != nil {
		return up(err)
	}
	current := ""
	if inFlight != nil {
		current = inFlight.ID
	}
	if owed != "" {
		done := settled == nil && current != owed
		if done && ((expect != nil && *expect == owed) || (expect == nil && inFlight == nil)) {
			return nil
		}
	}
	if expect != nil && (inFlight == nil || current != *expect) {
		return conflict("turn_not_in_flight", map[string]any{"turn_id": *expect, "in_flight_turn_id": turnID(inFlight), "esc_sent": false})
	}
	if expect == nil && owed == "" && seen != nil && inFlight != nil {
		livePaneWork := seen.turn == "" && inFlight.Origin == "external"
		if seen.turn != current && !livePaneWork {
			slog.Info("打斷的請求到達時在飛的那一筆已經結束，接著在飛的是別的回合：不按 Esc", "bot", botID, "seen", seen.turn, "now", current)
			return conflict("turn_not_in_flight", map[string]any{"turn_id": orNil(seen.turn), "in_flight_turn_id": current, "esc_sent": false})
		}
	}
	if inFlight != nil && s.Owes(botID, inFlight.ID) {
		return uncommittedInterrupt(run.ID, inFlight.ID, settled)
	}
	c, err := s.clientForRun(ctx, *run)
	if err != nil {
		return err
	}
	target, err := c.executionTarget(ctx, *run)
	if err != nil {
		return err
	}
	escAt := s.d.Clock.Now()
	sent := c.sendKeys(ctx, target, "esc")
	fate := keyFate(sent)
	if fate == KeyNotApplied {
		return up(sent)
	}
	s.NoteUserInterruptOf(ctx, *bot, *run, inFlight)
	clear := func() {
		var prompt *string
		if inFlight != nil {
			prompt = inFlight.PromptText
		}
		s.clearRestoredPrompt(ctx, c, *run, *bot, prompt)
	}
	if fate == KeyUnknown {
		if inFlight != nil {
			landed, err := s.unconfirmed(ctx, botID, run.ID, inFlight.ID, InterruptNote, escAt)
			if err != nil {
				clear()
				return uncommittedInterrupt(run.ID, inFlight.ID, err)
			}
			if landed {
				clear()
				return nil
			}
		}
		return conflict("interrupt_unconfirmed", map[string]any{
			"run_id": run.ID, "turn_id": turnID(inFlight), "esc_sent": "unknown", "retryable": true, "error": sent.Error(),
			"message": "Esc 送出去了但 herdr 沒有回，不知道進了沒有；回合先不收，等 log 裡出現中斷紀錄（或它的回聲）、或它自己結束。",
		})
	}
	if bot.Kind == "agy" && inFlight != nil {
		if landed, presses := s.agyEscLanded(ctx, c, target, *run); !landed {
			proven, err := s.unconfirmed(ctx, botID, run.ID, inFlight.ID, InterruptNote, escAt)
			if err != nil {
				clear()
				return uncommittedInterrupt(run.ID, inFlight.ID, err)
			}
			if !proven {
				return conflict("interrupt_unconfirmed", map[string]any{
					"run_id": run.ID, "turn_id": inFlight.ID, "esc_sent": true, "esc_presses": presses, "retryable": true,
					"message": fmt.Sprintf("Esc 按了 %d 次，agy 的畫面沒有出現中斷的跡象，回合可能還在跑；回合先不收，可以再試一次。", presses),
				})
			}
			clear()
			return nil
		}
	}
	if inFlight != nil {
		if err := s.Interrupted(ctx, botID, run.ID, inFlight.ID, InterruptNote); err != nil {
			clear()
			return uncommittedInterrupt(run.ID, inFlight.ID, err)
		}
	}
	clear()
	return nil
}

func (s *Service) inFlightAtArrival(ctx context.Context, botID ports.BotID) (*arrival, error) {
	unavailable := func(read string, cause error) error {
		slog.Warn("interrupt arrival snapshot could not be read; not sending Esc", "bot", botID, "read", read, "error", cause)
		return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
			"error": "interrupt_state_unavailable", "bot_id": botID, "read": read, "retryable": true, "sent": false, "retry_after_secs": 5,
			"message": "按下中斷時讀不到正在執行的回合，沒有送 Esc；稍後重試。", "detail": cause.Error(),
		}}
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return nil, unavailable("active_run", err)
	}
	if run == nil {
		return &arrival{}, nil
	}
	turn, err := s.inFlight(ctx, run.ID)
	if err != nil {
		return nil, unavailable("in_flight_turn", err)
	}
	if turn == nil || (turn.Delivery == "pending" && turn.ClaimedFromQueue != 0) {
		return &arrival{}, nil
	}
	return &arrival{turn: turn.ID}, nil
}

func (c client) readStyled(ctx context.Context, pane string) (ports.HerdrPaneRead, error) {
	r, err := c.h.PaneReadANSI(ctx, c.fence, c.session, pane, scanSource, scanLines)
	if err != nil && composer.AnsiUnsupported(err) {
		slog.Warn("herdr has no styled pane.read; using the plain read", "pane", pane, "error", err)
		return c.h.PaneRead(ctx, c.fence, c.session, pane, scanSource, scanLines)
	}
	return r, err
}

func (s *Service) clearRestoredPrompt(ctx context.Context, c client, run db.Run, bot db.Bot, expected *string) {
	pane := trimmed(run.PaneID)
	if bot.Kind == "agy" {
		_ = s.d.Clock.Sleep(ctx, 350*time.Millisecond)
		if pane != "" {
			s.d.Turns.RestoreAgyEcho(ctx, c.fence, c.session, pane)
		}
	}
	if kinds.Harness(bot.Kind) != "claude" || pane == "" || strings.TrimSpace(str(expected)) == "" {
		return
	}
	_ = s.d.Clock.Sleep(ctx, 400*time.Millisecond)
	s.race("abort_after_settle", bot.ID)
	if !s.abortBindingIsCurrent(ctx, run) {
		return
	}
	candidate, err := c.readStyled(ctx, pane)
	if err != nil {
		slog.Warn("interrupt: could not read the pane to look for a restored prompt; nothing cleared", "run", run.ID)
		return
	}
	if candidate.PaneID != pane || candidate.Source != string(scanSource) {
		return
	}
	if !restoredPromptMatches(bot.Kind, candidate.Text, *expected) {
		slog.Info("interrupt: composer holds no exact copy of the interrupted prompt; not clearing", "run", run.ID)
		return
	}
	s.race("abort_before_clear_key", bot.ID)
	fresh, err := c.readStyled(ctx, pane)
	if err != nil || fresh.PaneID != pane || fresh.Source != candidate.Source || fresh.Format != candidate.Format ||
		!composer.SameFrame(bot.Kind, candidate.Text, fresh.Text) ||
		!restoredPromptMatches(bot.Kind, fresh.Text, *expected) || !s.abortBindingIsCurrent(ctx, run) {
		return
	}
	if err := c.h.PaneSendKeys(ctx, c.fence, c.session, pane, []string{"ctrl+c"}); err != nil {
		slog.Warn("could not clear the restored prompt from the composer", "run", run.ID, "error", err)
		return
	}
	_ = s.d.Clock.Sleep(ctx, 400*time.Millisecond)
	after, err := c.readStyled(ctx, pane)
	if err == nil && composer.BoxStateFor(bot.Kind, after.Text) == composer.BoxEmpty {
		slog.Info("interrupt put the prompt back into the composer; cleared it", "run", run.ID)
		return
	}
	slog.Warn("cleared the restored prompt but the composer did not read back empty", "run", run.ID)
}

func restoredPromptMatches(kind, screen, expected string) bool {
	actual, ok := composer.ComposerTextWhole(kind, screen)
	return ok && sameRestoredPrompt(actual, expected)
}

func sameRestoredPrompt(actual, expected string) bool {
	actual = pastedcontent.Original(strings.TrimSpace(actual))
	expected = pastedcontent.Original(strings.TrimSpace(expected))
	return actual == expected || (strings.Contains(expected, "\t") && actual == strings.ReplaceAll(expected, "\t", ""))
}

func (s *Service) abortBindingIsCurrent(ctx context.Context, run db.Run) bool {
	now, err := s.activeRun(ctx, run.BotID)
	if err != nil || now == nil {
		return false
	}
	same := func(a, b *string) bool { return (a == nil) == (b == nil) && str(a) == str(b) }
	return now.ID == run.ID && now.State == "running" && same(now.PaneID, run.PaneID) && same(now.HerdrSession, run.HerdrSession) &&
		same(now.NativeSessionID, run.NativeSessionID) && same(now.TranscriptPath, run.TranscriptPath)
}

type AbortTarget struct {
	RunID  ports.RunID
	TurnID ports.TurnID
}

type AbortResult struct {
	Aborted       []ports.TurnID `json:"aborted"`
	KeysSent      bool           `json:"keys_sent"`
	KeyError      *string        `json:"key_error"`
	Status        string         `json:"status"`
	StatusSettled bool           `json:"status_settled"`
}

func abortNote(count int) string {
	if count > 1 {
		return fmt.Sprintf("回合已由使用者強制中止（共 %d 筆）", count)
	}
	return "回合已由使用者強制中止"
}

func (s *Service) checkAbortTarget(ctx context.Context, bot ports.BotID, target *AbortTarget) error {
	if target == nil {
		return nil
	}
	run, err := s.activeRun(ctx, bot)
	if err != nil {
		return up(err)
	}
	if run != nil && run.ID == target.RunID {
		turn, err := s.inFlight(ctx, run.ID)
		if err != nil {
			return up(err)
		}
		if turn != nil && turn.ID == target.TurnID {
			return nil
		}
	}
	return conflict("abort_target_changed", map[string]any{"expected_run_id": target.RunID, "expected_turn_id": target.TurnID})
}

func (s *Service) AbortTurns(ctx context.Context, botID ports.BotID, target *AbortTarget) (AbortResult, error) {
	out := AbortResult{Aborted: []ports.TurnID{}}
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return out, up(err)
	}
	defer guard.Unlock()
	ctx = context.WithoutCancel(ctx)
	if err := s.checkAbortTarget(ctx, botID, target); err != nil {
		return out, err
	}
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil {
		return out, up(err)
	}
	if bot == nil {
		return out, notFound("bot")
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return out, up(err)
	}
	if err := s.SettleLocked(ctx, botID, EvidenceNothing); err != nil {
		slog.Warn("上一次打斷欠著的收尾還是寫不進去", "bot", bot.Name, "error", err)
	}
	if err := s.checkAbortTarget(ctx, botID, target); err != nil {
		return out, err
	}
	var inFlight *db.Turn
	if run != nil {
		if inFlight, err = s.inFlight(ctx, run.ID); err != nil {
			return out, up(err)
		}
	}

	if inFlight != nil && kinds.IsAPI(bot.Kind) {
		key := APITurnKey{BotID: botID, RunID: run.ID, TurnID: inFlight.ID}
		if _, err := s.d.API.InterruptTurn(ctx, key); err != nil && !errors.Is(err, APIIdentityMismatch) {
			slog.Warn("API bot abort did not confirm the runner cancel", "bot", botID, "run", run.ID, "turn", inFlight.ID, "error_code", apiCode(err))
		}
	}

	var sentTo *client
	stillRunning := false
	if run != nil {
		c, err := s.clientForRun(ctx, *run)
		var t string
		if err == nil {
			if t, err = c.executionTarget(ctx, *run); err == nil {
				err = c.sendKeys(ctx, t, "esc")
			}
		}
		if err != nil {
			msg := err.Error()
			out.KeyError = &msg
		} else {
			out.KeysSent = true
			sentTo = &c
			if bot.Kind == "agy" && inFlight != nil {
				if landed, presses := s.agyEscLanded(ctx, c, t, *run); !landed {
					msg := fmt.Sprintf("Esc 按了 %d 次，agy 的畫面沒有出現中斷的跡象，回合可能還在跑；這一筆沒有收。", presses)
					out.KeyError = &msg
					stillRunning = true
				}
			}
		}
	}

	if run != nil {
		if inFlight != nil && !stillRunning {
			out.Aborted = append(out.Aborted, inFlight.ID)
		}
		s.NoteUserInterruptOf(ctx, *bot, *run, inFlight)
		if inFlight != nil && !stillRunning {
			var more int64
			if _, err := s.queryRow(ctx, "SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = ? AND t.id <> ? AND (t.status = 'in_flight' OR t.delivery = 'unknown')", []any{botID, inFlight.ID}, &more); err != nil {
				return out, up(err)
			}
			if target != nil {
				more = 0
			}
			if err := s.Interrupted(ctx, botID, run.ID, inFlight.ID, abortNote(1+int(more))); err != nil {
				return out, upstream(fmt.Sprintf("回合 %s 沒收成（稍後自動補上）：%v", inFlight.ID, err))
			}
		}
		if sentTo != nil {
			var prompt *string
			if inFlight != nil {
				prompt = inFlight.PromptText
			}
			s.clearRestoredPrompt(ctx, *sentTo, *run, *bot, prompt)
		}
	}
	running := ports.TurnID("")
	if stillRunning {
		running = inFlight.ID
	}
	if err := s.abortLeftovers(ctx, botID, target, inFlight == nil || stillRunning, running, &out); err != nil {
		return out, err
	}
	if run != nil && bot.Kind == "agy" && !stillRunning {
		if err := s.d.Turns.ClearAgyBusy(ctx, run.ID); err != nil {
			return out, up(err)
		}
	}
	if run != nil {
		out.Status, out.StatusSettled = s.settleStuckStatus(ctx, *bot, sentTo)
	}
	slog.Info("turn(s) force-aborted by user", "bot", bot.Name, "keys_sent", out.KeysSent, "aborted", len(out.Aborted))
	return out, nil
}

func (s *Service) abortLeftovers(ctx context.Context, botID ports.BotID, target *AbortTarget, noteNeeded bool, running ports.TurnID, out *AbortResult) error {
	var all []db.Turn
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		all, err = db.OpenOrUnknownTurns(ctx, q, botID)
		return err
	})
	if err != nil {
		return up(err)
	}
	aborted := make(map[ports.TurnID]bool, len(out.Aborted))
	for _, id := range out.Aborted {
		aborted[id] = true
	}
	var turns, fresh []db.Turn
	for _, t := range all {
		if (target != nil && target.TurnID != t.ID) || (aborted[t.ID] && t.Delivery != "unknown") || (running != "" && t.ID == running) {
			continue
		}
		turns = append(turns, t)
		if !aborted[t.ID] {
			fresh = append(fresh, t)
		}
	}
	if len(turns) == 0 {
		return nil
	}
	var note *db.Message
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		for _, t := range turns {
			switch {
			case t.Status == "in_flight":
				if _, err := db.FailInFlightTurn(ctx, q, t.ID, db.FailDeliveryIfUnsure); err != nil {
					return err
				}
			case t.Delivery == "unknown":
				if _, err := q.ExecContext(ctx, "UPDATE turns SET delivery='failed' WHERE id=? AND delivery='unknown'", t.ID); err != nil {
					return err
				}
			}
		}
		if len(fresh) > 0 && noteNeeded {
			first := fresh[0]
			m, err := messages.InsertTx(ctx, q, systemNote(first.ConversationID, first.ID, abortNote(len(fresh))))
			if err != nil {
				return err
			}
			note = &m
		}
		return nil
	})
	if err != nil {
		return up(err)
	}
	if note != nil {
		s.d.Events.EmitMessageAdded(ctx, botID, *note)
	}
	for _, t := range fresh {
		out.Aborted = append(out.Aborted, t.ID)
	}
	for _, t := range turns {
		s.d.Events.EmitTurn(ctx, t.ID)
	}
	return nil
}

func systemNote(conversation string, turn ports.TurnID, content string) messages.NewMessage {
	return messages.NewMessage{ConversationID: conversation, TurnID: &turn, Role: "system", Content: content, Source: "system"}
}
