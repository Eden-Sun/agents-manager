package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/localslash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	CodexLogWaitRetries int64 = 3
	maintRetryCap             = 15 * time.Second
)

func RolloutWaitKey(run db.Run) string {
	session := ""
	if run.NativeSessionID != nil {
		session = *run.NativeSessionID
	}
	return run.ID + ":" + session
}

func queuedFromTheUser(turn db.Turn) bool {
	return turn.Origin == "web" && turn.QueueClass == ports.QueueClassUser.String() && (turn.AwaitsIdle == 1 || turn.AwaitsStart == 1)
}

func (s *Service) FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error {
	bot, err := lockedBot(guard)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	before := s.readFailureCount(bot)
	err = s.flush(ctx, bot)
	if err != nil && s.readFailureCount(bot) == before {
		s.scheduleReadFailureRetry(bot, withdrawalRecheck)
	}
	if s.readFailureCount(bot) == before {
		s.forgetReadFailures(bot)
	}
	return err
}

func (s *Service) windowState(ctx context.Context) (held *ports.WindowHeld, unreadable bool) {
	held, broken, err := s.d.Maintenance.WindowHeld(ctx)
	if err != nil || broken != nil {
		return nil, true
	}
	return held, false
}

func (s *Service) retryAfter(w ports.WindowHeld) time.Duration {
	left, ok := until(w.ExpiresAt, s.d.Clock.Now())
	if !ok {
		left = 0
	}
	return min(max(left.Truncate(time.Second), time.Second), maintRetryCap)
}

func (s *Service) shouldLogMaintHold(bot ports.BotID, turn ports.TurnID, held ports.WindowHeld) bool {
	key := maintHoldLog{
		turn:      turn,
		resource:  held.Resource,
		owner:     held.Owner,
		fence:     held.Fence,
		expiresAt: held.ExpiresAt,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.maintLogged[bot]; ok && prev == key {
		return false
	}
	s.maintLogged[bot] = key
	return true
}

func (s *Service) clearMaintHoldLog(bot ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.maintLogged, bot)
}

func (s *Service) flush(ctx context.Context, botID ports.BotID) error {
	unreadableRetry := time.Duration(ports.UnreadableRetrySecs) * time.Second
	first, err := s.bot(ctx, botID)
	if err != nil {
		return err
	}
	if first == nil {
		return errors.New("queued bot is unavailable")
	}
	if kinds.IsAPI(first.Kind) {
		return nil
	}
	if s.metaAutoStopped(ctx, *first) {
		return nil
	}
	agy := first.Kind == "agy"
	to, err := s.handedOffTo(ctx, botID)
	if err != nil {
		slog.Warn("讀不到專案是否已移交：排著的 prompt 留在佇列，稍後重新判斷", "bot", botID, "error", err)
		s.scheduleReadFailureRetry(botID, unreadableRetry)
		return nil
	}
	if to != nil {
		slog.Info("queued prompts held: the project was handed off", "bot", botID, "handed_off_to", *to)
		return nil
	}
	conv, err := db.EnsureConversationID(ctx, s.d.Store, botID)
	if err != nil {
		slog.Warn("could not get conversation for queued prompt flush", "bot", botID, "error", err)
		s.scheduleReadFailureRetry(botID, withdrawalRecheck)
		return nil
	}
	var queued *db.Turn
	if err := s.read(func(q db.CoreConn) error {
		queued, err = db.QueuedTurn(ctx, q, conv)
		return err
	}); err != nil || queued == nil {
		if err == nil && queued == nil {
			s.clearMaintHoldLog(botID)
		}
		return err
	}
	turn := *queued
	if agy {
		if done, err := s.d.Gates.AgyRecover(ctx, botID, turn); err != nil || done {
			return err
		}
	}
	current, err := s.bot(ctx, botID)
	if err != nil {
		return err
	}
	if current != nil && current.DeletedAt != nil {
		_, err := s.RevokeQueuedTurn(ctx, turn.ID, "bot 已被刪除，排著的 prompt 不再送出")
		return err
	}
	why, err := s.AssignmentWithdrawal(ctx, turn.ID)
	if err != nil {
		slog.Warn("讀不到交辦是否已撤回：排著的 prompt 留在佇列，稍後重新判斷", "bot", botID, "turn", turn.ID, "error", err)
		s.scheduleReadFailureRetry(botID, withdrawalRecheck)
		return fmt.Errorf("讀不到交辦是否已撤回：排著的 prompt 留在佇列: %w", err)
	}
	if why != nil {
		if _, err := s.RevokeQueuedTurn(ctx, turn.ID, *why); err != nil {
			s.scheduleReadFailureRetry(botID, withdrawalRecheck)
			return fmt.Errorf("交辦已經不要了，排著的這一則卻撤不掉：留在佇列，稍後再撤: %w", err)
		}
		return nil
	}
	if withdrawn, err := s.withdrawInvalidSchedule(ctx, turn.ID); err != nil || withdrawn {
		return err
	}
	if turn.NextFlushAt != nil {
		if left, ok := until(*turn.NextFlushAt, s.d.Clock.Now()); ok && left > 0 {
			s.ScheduleFlushRetry(botID, left)
			return nil
		}
	}
	active, err := s.activeRun(ctx, botID)
	if err != nil || active == nil {
		return err
	}
	run := *active
	if run.State == "running" && (run.AgentStatus == "blocked" || run.AgentStatus == "unknown") {
		if accepted, err := s.d.Gates.AcceptResumeMenu(ctx, run); err == nil && accepted {
			again, err := s.activeRun(ctx, botID)
			if err != nil || again == nil {
				return err
			}
			run = *again
		}
	}
	if run.State != "running" || run.AgentStatus == "blocked" || run.AgentStatus == "working" {
		return nil
	}
	var awaitsIdle int64
	var inFlight *db.Turn
	if err := s.read(func(q db.CoreConn) error {
		fresh, err := db.Fetch[db.Turn](ctx, q, turn.ID)
		if err != nil {
			return err
		}
		if fresh == nil {
			return fmt.Errorf("queued turn %s is gone", turn.ID)
		}
		awaitsIdle = fresh.AwaitsIdle
		return nil
	}); err != nil {
		return err
	}
	if awaitsIdle == 1 && run.AgentStatus != "idle" {
		return nil
	}
	if err := s.read(func(q db.CoreConn) error {
		inFlight, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	}); err != nil {
		return err
	}
	if inFlight != nil && !(agy && queuedFromTheUser(turn)) {
		return nil
	}
	found, err := s.bot(ctx, botID)
	if err != nil || found == nil {
		return err
	}
	bot := *found
	held, unreadable := s.windowState(ctx)
	if unreadable {
		slog.Warn("維護窗口狀態讀不到：排隊的 prompt 留在佇列，稍後重新判斷", "bot", botID, "turn", turn.ID)
		s.scheduleReadFailureRetry(botID, unreadableRetry)
		return nil
	}
	if held != nil {
		if s.shouldLogMaintHold(botID, turn.ID, *held) {
			slog.Info("維護窗口開著：排隊的 prompt 等窗口關掉再送", "bot", botID, "turn", turn.ID, "until", held.ExpiresAt, "holder", held.Owner)
		}
		s.ScheduleFlushRetry(botID, s.retryAfter(*held))
		return nil
	}
	s.clearMaintHoldLog(botID)
	if gate := s.d.Gates.ResumeGate(ctx, bot, run, conv); gate.Waiting {
		slog.Info("resume 還沒驗證：排隊的 prompt 等 claude 回報 session 再送", "bot", botID, "turn", turn.ID, "session", gate.Expected, "wait", gate.Left)
		s.ScheduleFlushRetry(botID, gate.Left)
		return nil
	}
	withdrawn, err := s.d.Gates.WithdrawUnlessResumed(ctx, turn, run)
	if err != nil {
		s.scheduleReadFailureRetry(botID, withdrawalRecheck)
		return fmt.Errorf("續行提示該撤卻撤不掉：留在佇列，稍後再撤: %w", err)
	}
	if withdrawn {
		return nil
	}
	if hit, unreadable := s.blockingHit(ctx, bot, turn.ID); hit != nil {
		if unreadable && s.unreadableHoldExpired(turn.ID) {
			if _, err := s.RevokeQueuedTurn(ctx, turn.ID, unreadableHoldWhy); err != nil {
				s.scheduleReadFailureRetry(botID, withdrawalRecheck)
				return fmt.Errorf("讀不出額度憑據的這一則等到上限卻撤不掉：留在佇列，稍後再撤: %w", err)
			}
			s.resolve(turn.ID)
			s.ScheduleFlushQueued(botID)
			return nil
		}
		wait := RecheckIn(hit.Until, s.d.Clock.Now())
		s.noteHeld(botID)
		slog.Info("目標身份還沒有額度：排隊的 prompt 等額度回來或換身份再送", "bot", botID, "turn", turn.ID, "wait", wait)
		s.ScheduleFlushRetry(botID, wait)
		return nil
	}
	if inFlight != nil {
		return s.d.Gates.AgyInsert(ctx, bot, run, *inFlight, turn)
	}
	if bot.Kind == "agy" {
		if err := s.d.Gates.AgyRestoreBusy(ctx, run); err != nil {
			return err
		}
		if s.d.Gates.AgyHoldsBusy(run.ID, turn.ID) {
			slog.Info("agy 還有背景工作或子 agent 在跑（herdr 仍報 idle）：排隊的 prompt 等它完全閒置再送", "bot", botID, "turn", turn.ID)
			s.ScheduleFlushRetry(botID, 15*time.Second)
			return nil
		}
	}
	if !queuedFromTheUser(turn) {
		if left, ok := s.d.Gates.InterruptGraceLeft(ctx, bot, run, conv); ok {
			slog.Info("使用者剛 interrupt：排隊的派工等寬限結束再送", "bot", botID, "turn", turn.ID, "wait", left)
			s.ScheduleFlushRetry(botID, left)
			return nil
		}
	}
	text := ""
	if turn.PromptText != nil {
		text = *turn.PromptText
	}
	if strings.TrimSpace(text) == "" {
		if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := turnctl.SetStatusOn(ctx, q, turn.ID, "queued", "failed", "prompt 是空的，送不出去")
			return err
		}); err != nil {
			s.ScheduleFlushRetry(botID, queueRetryBase)
			return fmt.Errorf("空的 prompt 收不成 failed：留在佇列，稍後再收: %w", err)
		}
		s.d.Messages.EmitTurn(ctx, turn.ID)
		return nil
	}
	denial, err := s.d.Gates.RelayQueueDenial(ctx, turn.ID)
	if err != nil {
		s.scheduleReadFailureRetry(botID, withdrawalRecheck)
		return fmt.Errorf("relay authorization unavailable; prompt remains queued: %w", err)
	}
	if denial != nil {
		if _, err := s.RevokeQueuedTurn(ctx, turn.ID, *denial); err != nil {
			s.scheduleReadFailureRetry(botID, withdrawalRecheck)
			return fmt.Errorf("relay authorization denied; queued prompt could not be withdrawn: %w", err)
		}
		return nil
	}
	if s.beforeClaim != nil {
		s.beforeClaim(botID)
	}
	ctx = context.WithoutCancel(ctx)
	outcome, claimed, err := s.claimForFlush(ctx, bot, run, turn.ID, awaitsIdle)
	if err != nil {
		return err
	}
	if !claimed {
		s.ScheduleFlushRetry(botID, withdrawalRecheck)
		return nil
	}
	if outcome.Kind != turnctl.Applied {
		slog.Info("排隊的 prompt 沒認領到：留在佇列", "bot", botID, "turn", turn.ID, "run", run.ID, "outcome", outcome)
		if outcome.Kind == turnctl.Fenced {
			s.scheduleReadFailureRetry(botID, withdrawalRecheck)
		}
		return nil
	}
	return s.deliverClaimed(ctx, bot, run, turn, conv, text)
}

func (s *Service) claimForFlush(ctx context.Context, bot db.Bot, run db.Run, turn ports.TurnID, awaitsIdle int64) (out turnctl.Outcome, claimed bool, err error) {
	report := ClaudeNoReceipt
	if kinds.Harness(bot.Kind) == "claude" && awaitsIdle == 1 {
		report = s.d.Gates.ClaudeWorkingReport(ctx, run)
	}
	switch report {
	case ClaudeNoReceipt:
		out, err = s.claim(ctx, turn, run.ID)
		return out, true, err
	case ClaudeIdle:
		err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
			state, err := s.d.Gates.IdleReceiptState(ctx, q, run)
			if err != nil || state != ClaudeIdle {
				return err
			}
			claimed = true
			out, err = turnctl.ClaimQueued(ctx, q, turn, run.ID)
			return err
		})
		return out, claimed, err
	case ClaudeUnknown, ClaudeWorking:
	}
	return out, false, nil
}

func (s *Service) deliverClaimed(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn, conv, text string) error {
	botID := bot.ID
	s.d.Messages.EmitTurn(ctx, turn.ID)

	if held, unreadable := s.windowState(ctx); held != nil || unreadable {
		wait := time.Duration(ports.UnreadableRetrySecs) * time.Second
		if held != nil {
			wait = s.retryAfter(*held)
		}
		at := isoAt(s.d.Clock.Now().Add(wait))
		slog.Info("認領後發現維護窗口已經握著（或讀不到）：一個字都不打，放回佇列，不花重試", "bot", botID, "turn", turn.ID, "until", at)
		if err := s.d.Owed.ReleaseClaimOwed(ctx, botID, turn.ID, at); err != nil {
			return fmt.Errorf("認領了排隊的 prompt、一個字都沒打，卻放不回佇列（記成欠著）: %w", err)
		}
		return nil
	}

	waitKey := RolloutWaitKey(run)
	putBack := func(reason string) error {
		if err := s.d.Owed.PutBackOwed(ctx, botID, conv, turn.ID, reason, waitKey); err != nil {
			return fmt.Errorf("認領了排隊的 prompt、一個字都沒打，卻放不回佇列（記成欠著）: %w", err)
		}
		return nil
	}
	if err := s.d.Gates.PaneReadyForPrompt(ctx, bot, run, conv); err != nil {
		return putBack("pane not ready for a prompt: " + err.Error())
	}
	client, err := s.d.Delivery.ClientForRun(ctx, run)
	if err != nil {
		return putBack("no herdr client: " + err.Error())
	}
	waitedForLog := turn.RolloutWaitKey != nil && *turn.RolloutWaitKey == waitKey && turn.RolloutWaits >= CodexLogWaitRetries
	var freshText *string
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		fresh, err := db.Fetch[db.Turn](ctx, q, turn.ID)
		if err == nil && fresh != nil {
			freshText = fresh.PromptText
		}
		return err
	}); err != nil {
		return putBack("prompt text re-read failed: " + err.Error())
	}
	if freshText != nil && strings.TrimSpace(*freshText) != "" {
		text = *freshText
	}
	result, err := s.d.Delivery.DeliverQueuedPrompt(ctx, client, run, bot, text, waitedForLog)
	record := DeliveryRecord{Stored: "unknown", AutoResend: true}
	delivery := "unknown"
	closeFailed := func(note, context string) error {
		if _, err := s.d.Owed.CloseOwed(ctx, botID, turn.ID, "failed", note); err != nil {
			return fmt.Errorf("%s: %w", context, err)
		}
		return nil
	}
	var herdrErr *herdr.HerdrError
	switch {
	case err != nil && errors.As(err, &herdrErr) && herdrErr.Code == "agent_blocked":
		return closeFailed("delivery failed: "+err.Error(), "herdr 拒收了排隊的 prompt，回合卻收不成 failed（記成欠著）")
	case err != nil:
		slog.Warn("queued prompt delivery unknown", "bot", botID, "error", err)
	case result.Kind == NotAttempted && result.Retry:
		return putBack(result.Reason)
	case result.Kind == NotAttempted:
		return closeFailed("沒有送出（"+result.Reason+"）：這一則在這個 bot 上沒有辦法照原樣送出，所以一個字都沒打。",
			"排隊的 prompt 一個字都沒打、送不出去，回合卻收不成 failed（記成欠著）")
	case result.Kind == Unproven || result.Kind == DeliveredNone:
		slog.Warn("queued prompt delivery could not be proven", "bot", botID, "reason", result.Reason)
	default:
		record, _ = result.Record()
		delivery = "unverified"
		if result.Kind == Submitted {
			delivery = "ok"
		}
	}
	if cmd, ok := localslash.Claude(bot.Kind, text); ok {
		return s.settleLocalSlash(ctx, run, botID, turn.ID, cmd, result, err)
	}
	written := s.d.Owed.DeliveredOwed(ctx, botID, turn.ID, record)
	if delivery == "ok" || delivery == "unverified" {
		s.d.After.ArmStallAndProgress(ctx, run.ID, botID, turn.ID)
	}
	if delivery == "unknown" && written == nil {
		s.d.After.WatchLateProof(run.ID, botID, turn.ID)
	}
	if written != nil {
		return fmt.Errorf("排隊的 prompt 送出去了，送達結果卻寫不進去（記成欠著）: %w", written)
	}
	return nil
}
