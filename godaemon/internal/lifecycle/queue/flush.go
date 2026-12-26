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
	deliverypkg "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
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

type flushPass struct {
	bot        ports.BotID
	agy        bool
	conv       string
	turn       db.Turn
	run        db.Run
	owner      db.Bot
	awaitsIdle int64
	inFlight   *db.Turn
}

func (s *Service) flush(ctx context.Context, botID ports.BotID) error {
	if s.d.OnPhone != nil && s.d.OnPhone(botID) {
		return nil
	}
	endTyping := func() {}
	defer func() { endTyping() }()
	p := &flushPass{bot: botID}
	for _, gate := range []func(context.Context, *flushPass) (bool, error){
		s.ownerTakesQueue,
		s.headOfQueue,
		s.headStillWanted,
		s.runReady,
		func(ctx context.Context, p *flushPass) (bool, error) {
			if s.d.BeginTyping != nil {
				endTyping = s.d.BeginTyping(p.bot, p.turn.ID)
			}
			return s.maintenanceOpen(ctx, p)
		},
		s.resumeSettled,
		s.quotaOpen,
		s.agentQuiet,
		s.promptSendable,
	} {
		if stop, err := gate(ctx, p); stop || err != nil {
			return err
		}
	}
	return s.claimAndDeliver(ctx, p)
}

func (s *Service) ownerTakesQueue(ctx context.Context, p *flushPass) (bool, error) {
	first, err := s.bot(ctx, p.bot)
	if err != nil {
		return true, err
	}
	if first == nil {
		return true, errors.New("queued bot is unavailable")
	}
	if kinds.IsAPI(first.Kind) || s.metaAutoStopped(ctx, *first) {
		return true, nil
	}
	p.owner, p.agy = *first, first.Kind == "agy"
	to, err := s.handedOffTo(ctx, p.bot)
	if err != nil {
		slog.Warn("讀不到專案是否已移交：排著的 prompt 留在佇列，稍後重新判斷", "bot", p.bot, "error", err)
		s.scheduleReadFailureRetry(p.bot, time.Duration(ports.UnreadableRetrySecs)*time.Second)
		return true, nil
	}
	if to != nil {
		slog.Info("queued prompts held: the project was handed off", "bot", p.bot, "handed_off_to", *to)
		return true, nil
	}
	return false, nil
}

func (s *Service) headOfQueue(ctx context.Context, p *flushPass) (bool, error) {
	conv, err := db.EnsureConversationID(ctx, s.d.Store, p.bot)
	if err != nil {
		slog.Warn("could not get conversation for queued prompt flush", "bot", p.bot, "error", err)
		s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
		return true, nil
	}
	p.conv = conv
	var queued *db.Turn
	if err := s.read(func(q db.CoreConn) error {
		queued, err = db.QueuedTurn(ctx, q, conv)
		return err
	}); err != nil {
		return true, err
	}
	if queued == nil {
		s.clearMaintHoldLog(p.bot)
		return true, nil
	}
	p.turn = *queued
	if !p.agy {
		return false, nil
	}
	if done, err := s.d.Gates.AgyRecover(ctx, p.bot, p.turn); err != nil || done {
		return true, err
	}
	current, err := s.bot(ctx, p.bot)
	if err != nil {
		return true, err
	}
	if current != nil {
		p.owner = *current
	}
	return false, nil
}

func (s *Service) headStillWanted(ctx context.Context, p *flushPass) (bool, error) {
	if p.owner.DeletedAt != nil {
		_, err := s.RevokeQueuedTurn(ctx, p.turn.ID, "bot 已被刪除，排著的 prompt 不再送出")
		return true, err
	}
	why, err := s.AssignmentWithdrawal(ctx, p.turn.ID)
	if err != nil {
		slog.Warn("讀不到交辦是否已撤回：排著的 prompt 留在佇列，稍後重新判斷", "bot", p.bot, "turn", p.turn.ID, "error", err)
		s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
		return true, fmt.Errorf("讀不到交辦是否已撤回：排著的 prompt 留在佇列: %w", err)
	}
	if why != nil {
		if _, err := s.RevokeQueuedTurn(ctx, p.turn.ID, *why); err != nil {
			s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
			return true, fmt.Errorf("交辦已經不要了，排著的這一則卻撤不掉：留在佇列，稍後再撤: %w", err)
		}
		return true, nil
	}
	if withdrawn, err := s.withdrawInvalidSchedule(ctx, p.turn.ID); err != nil || withdrawn {
		return true, err
	}
	if p.turn.NextFlushAt != nil {
		if left, ok := until(*p.turn.NextFlushAt, s.d.Clock.Now()); ok && left > 0 {
			s.ScheduleFlushRetry(p.bot, left)
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) runReady(ctx context.Context, p *flushPass) (bool, error) {
	active, err := s.activeRun(ctx, p.bot)
	if err != nil || active == nil {
		return true, err
	}
	p.run = *active
	if p.run.State == "running" && (p.run.AgentStatus == "blocked" || p.run.AgentStatus == "unknown") {
		if accepted, err := s.d.Gates.AcceptResumeMenu(ctx, p.run); err == nil && accepted {
			again, err := s.activeRun(ctx, p.bot)
			if err != nil || again == nil {
				return true, err
			}
			p.run = *again
		}
	}
	if p.run.State != "running" || p.run.AgentStatus == "blocked" || p.run.AgentStatus == "working" {
		return true, nil
	}
	if held, err := s.holdUntilReady(ctx, p); held || err != nil {
		return true, err
	}
	if err := s.read(func(q db.CoreConn) error {
		fresh, err := db.Fetch[db.Turn](ctx, q, p.turn.ID)
		if err != nil {
			return err
		}
		if fresh == nil {
			return fmt.Errorf("queued turn %s is gone", p.turn.ID)
		}
		p.awaitsIdle = fresh.AwaitsIdle
		if fresh.AwaitsStart != 1 || !queuedFromTheUser(*fresh) {
			return nil
		}
		later, err := queryBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM turns WHERE run_id=?)", p.run.ID)
		if later {
			p.awaitsIdle = 1
		}
		return err
	}); err != nil {
		return true, err
	}
	if p.awaitsIdle == 1 && p.run.AgentStatus != "idle" {
		return true, nil
	}
	if err := s.read(func(q db.CoreConn) (err error) {
		p.inFlight, err = db.InFlightTurn(ctx, q, p.run.ID)
		return err
	}); err != nil {
		return true, err
	}
	if p.inFlight != nil && !(p.agy && queuedFromTheUser(p.turn)) {
		return true, nil
	}
	found, err := s.bot(ctx, p.bot)
	if err != nil || found == nil {
		return true, err
	}
	p.owner = *found
	return false, nil
}

func (s *Service) maintenanceOpen(ctx context.Context, p *flushPass) (bool, error) {
	held, unreadable := s.windowState(ctx)
	if unreadable {
		slog.Warn("維護窗口狀態讀不到：排隊的 prompt 留在佇列，稍後重新判斷", "bot", p.bot, "turn", p.turn.ID)
		s.scheduleReadFailureRetry(p.bot, time.Duration(ports.UnreadableRetrySecs)*time.Second)
		return true, nil
	}
	if held != nil {
		if s.shouldLogMaintHold(p.bot, p.turn.ID, *held) {
			slog.Info("維護窗口開著：排隊的 prompt 等窗口關掉再送", "bot", p.bot, "turn", p.turn.ID, "until", held.ExpiresAt, "holder", held.Owner)
		}
		s.ScheduleFlushRetry(p.bot, s.retryAfter(*held))
		return true, nil
	}
	s.clearMaintHoldLog(p.bot)
	return false, nil
}

func (s *Service) resumeSettled(ctx context.Context, p *flushPass) (bool, error) {
	if gate := s.d.Gates.ResumeGate(ctx, p.owner, p.run, p.conv); gate.Waiting {
		slog.Info("resume 還沒驗證：排隊的 prompt 等 claude 回報 session 再送", "bot", p.bot, "turn", p.turn.ID, "session", gate.Expected, "wait", gate.Left)
		s.ScheduleFlushRetry(p.bot, gate.Left)
		return true, nil
	}
	withdrawn, err := s.d.Gates.WithdrawUnlessResumed(ctx, p.turn, p.run)
	if err != nil {
		s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
		return true, fmt.Errorf("續行提示該撤卻撤不掉：留在佇列，稍後再撤: %w", err)
	}
	return withdrawn, nil
}

func (s *Service) quotaOpen(ctx context.Context, p *flushPass) (bool, error) {
	hit, unreadable := s.blockingHit(ctx, p.owner, p.turn.ID)
	if hit == nil {
		return false, nil
	}
	if unreadable && s.unreadableHoldExpired(p.turn.ID) {
		if _, err := s.RevokeQueuedTurn(ctx, p.turn.ID, unreadableHoldWhy); err != nil {
			s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
			return true, fmt.Errorf("讀不出額度憑據的這一則等到上限卻撤不掉：留在佇列，稍後再撤: %w", err)
		}
		s.resolve(p.turn.ID)
		s.ScheduleFlushQueued(p.bot)
		return true, nil
	}
	wait := RecheckIn(hit.Until, s.d.Clock.Now())
	s.noteHeld(p.bot)
	slog.Info("目標身份還沒有額度：排隊的 prompt 等額度回來或換身份再送", "bot", p.bot, "turn", p.turn.ID, "wait", wait)
	s.ScheduleFlushRetry(p.bot, wait)
	return true, nil
}

func (s *Service) agentQuiet(ctx context.Context, p *flushPass) (bool, error) {
	if p.inFlight != nil {
		return true, s.d.Gates.AgyInsert(ctx, p.owner, p.run, *p.inFlight, p.turn)
	}
	if p.owner.Kind == "agy" {
		if err := s.d.Gates.AgyRestoreBusy(ctx, p.run); err != nil {
			return true, err
		}
		if s.d.Gates.AgyHoldsBusy(p.run.ID, p.turn.ID) {
			slog.Info("agy 還有背景工作或子 agent 在跑（herdr 仍報 idle）：排隊的 prompt 等它完全閒置再送", "bot", p.bot, "turn", p.turn.ID)
			s.ScheduleFlushRetry(p.bot, 15*time.Second)
			return true, nil
		}
	}
	if !queuedFromTheUser(p.turn) {
		if left, ok := s.d.Gates.InterruptGraceLeft(ctx, p.owner, p.run, p.conv); ok {
			slog.Info("使用者剛 interrupt：排隊的派工等寬限結束再送", "bot", p.bot, "turn", p.turn.ID, "wait", left)
			s.ScheduleFlushRetry(p.bot, left)
			return true, nil
		}
	}
	return false, nil
}

func promptText(turn db.Turn) string {
	if turn.PromptText == nil {
		return ""
	}
	return *turn.PromptText
}

func (s *Service) promptSendable(ctx context.Context, p *flushPass) (bool, error) {
	if strings.TrimSpace(promptText(p.turn)) == "" {
		if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := turnctl.SetStatusOn(ctx, q, p.turn.ID, "queued", "failed", "prompt 是空的，送不出去")
			return err
		}); err != nil {
			s.ScheduleFlushRetry(p.bot, queueRetryBase)
			return true, fmt.Errorf("空的 prompt 收不成 failed：留在佇列，稍後再收: %w", err)
		}
		s.d.Messages.EmitTurn(ctx, p.turn.ID)
		return true, nil
	}
	denial, err := s.d.Gates.RelayQueueDenial(ctx, p.turn.ID)
	if err != nil {
		s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
		return true, fmt.Errorf("relay authorization unavailable; prompt remains queued: %w", err)
	}
	if denial != nil {
		if _, err := s.RevokeQueuedTurn(ctx, p.turn.ID, *denial); err != nil {
			s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
			return true, fmt.Errorf("relay authorization denied; queued prompt could not be withdrawn: %w", err)
		}
		return true, nil
	}
	return false, nil
}

func (s *Service) claimAndDeliver(ctx context.Context, p *flushPass) error {
	if s.beforeClaim != nil {
		s.beforeClaim(p.bot)
	}
	ctx = context.WithoutCancel(ctx)
	outcome, claimed, err := s.claimForFlush(ctx, p.owner, p.run, p.turn.ID, p.awaitsIdle)
	if err != nil {
		return err
	}
	if !claimed {
		s.ScheduleFlushRetry(p.bot, withdrawalRecheck)
		return nil
	}
	if outcome.Kind != turnctl.Applied {
		slog.Info("排隊的 prompt 沒認領到：留在佇列", "bot", p.bot, "turn", p.turn.ID, "run", p.run.ID, "outcome", outcome)
		if outcome.Kind == turnctl.Fenced {
			s.scheduleReadFailureRetry(p.bot, withdrawalRecheck)
		}
		return nil
	}
	return s.deliverClaimed(ctx, p.owner, p.run, p.turn, p.conv, promptText(p.turn))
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
		if ports.IsStopUnconfirmed(err) {
			if err := s.d.Owed.ReleaseClaimOwed(ctx, botID, turn.ID, isoAt(s.d.Clock.Now().Add(queueRetryBase))); err != nil {
				return fmt.Errorf("認領了排隊的 prompt、一個字都沒打，卻放不回佇列（記成欠著）: %w", err)
			}
			return nil
		}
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
	var herdrErr *herdr.HerdrError
	refused := errors.As(err, &herdrErr) && herdrErr.Code == "agent_blocked" && deliverypkg.EffectOf(result, err) == deliverypkg.NothingTyped
	record := DeliveryRecord{Stored: "unknown", AutoResend: true}
	delivery := "unknown"
	closeFailed := func(note, context string) error {
		if _, err := s.d.Owed.CloseOwed(ctx, botID, turn.ID, "failed", note); err != nil {
			return fmt.Errorf("%s: %w", context, err)
		}
		return nil
	}
	switch {
	case refused:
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
