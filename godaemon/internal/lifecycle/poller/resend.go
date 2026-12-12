package poller

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	resendRetry = 3 * time.Second

	sqlClaimResend    = "UPDATE turns SET resend_count = resend_count + 1 WHERE id = ? AND resend_count < ?"
	sqlRefundResend   = "UPDATE turns SET resend_count = resend_count - 1 WHERE id = ? AND resend_count > 0"
	sqlResendUnproven = "UPDATE turns SET delivery='unknown', delivery_verified=0 WHERE id=? AND status='in_flight' AND delivery='ok'"
)

type resendKind int

const (
	resendSkipped resendKind = iota
	resendSent
	resendBlocked
	resendUnproven
	resendUnprovenOwed
	resendUnreadable
	resendRefundOwed
)

type resendResult struct {
	kind  resendKind
	why   string
	retry bool
}

func (w *StallWatch) claimResend(ctx context.Context, turn ports.TurnID) (bool, error) {
	claimed := false
	err := w.d.DB.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlClaimResend, turn, MaxPromptResends)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		claimed = n > 0
		return err
	})
	return claimed && err == nil, err
}

func (w *StallWatch) refundResend(ctx context.Context, turn ports.TurnID) error {
	return w.d.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlRefundResend, turn)
		return err
	})
}

func resendCannotTell(turn ports.TurnID, err error) resendResult {
	slog.Warn("cannot tell whether a lost prompt should be re-delivered; not failing the turn on it", "turn", turn, "error", err)
	return resendResult{kind: resendUnreadable}
}

func (w *StallWatch) resendWithRetry(ctx context.Context, st *stallState) (last resendResult, current bool) {
	st.blocked = nil
	for attempt := range 2 {
		if attempt > 0 && w.d.Clock.Sleep(ctx, resendRetry) != nil {
			return last, false
		}
		guard, ok := w.lockCurrent(ctx, st)
		if !ok {
			return last, false
		}
		last = w.resendLocked(ctx, st)
		guard.Unlock()
		if last.kind == resendSent {
			st.blocked = nil
			return last, true
		}
		if last.kind != resendBlocked {
			return last, true
		}
		why := last.why
		st.blocked = &why
		if !last.retry {
			return last, true
		}
	}
	return last, true
}

func (w *StallWatch) resendLocked(ctx context.Context, st *stallState) resendResult {
	skipped := resendResult{}
	run, err := w.d.State.Run(ctx, st.run)
	if err != nil {
		return resendCannotTell(st.turn, err)
	}
	if run == nil || run.AgentStatus == "working" || run.AgentStatus == "blocked" {
		return skipped
	}
	turn, err := w.d.State.InFlightTurn(ctx, st.run)
	if err != nil {
		return resendCannotTell(st.turn, err)
	}
	if !awaitingOurTurn(run, turn, st.turn) || turn.AutoResend == 0 {
		return skipped
	}
	bot, err := w.d.State.Bot(ctx, run.BotID)
	if err != nil {
		return resendCannotTell(st.turn, err)
	}
	if bot == nil || run.PaneID == nil {
		return skipped
	}
	client, err := w.d.Host.StallClient(ctx, *run)
	if err != nil {
		return skipped
	}
	text, err := client.Read(ctx, *run.PaneID, string(ports.PaneReadRecentUnwrapped), ResendScanLines)
	if err != nil || !PromptNeverReachedScreen(bot.Kind, text, st.sent) || len(st.sent) == 0 {
		return skipped
	}
	if err := w.d.Host.MayType("stall resend"); err != nil {
		slog.Warn("re-delivery is not allowed here; nothing typed", "run", st.run, "turn", st.turn, "error", err)
		return resendResult{kind: resendBlocked, why: "typing_not_allowed"}
	}
	claimed, err := w.claimResend(ctx, st.turn)
	if err != nil {
		return resendCannotTell(st.turn, err)
	}
	if !claimed {
		return skipped
	}
	out, err := client.Redeliver(ctx, *run, *bot, st.sent[0])
	if err != nil {
		slog.Warn("re-delivering a lost prompt failed after typing started", "run", st.run, "turn", st.turn, "error", err)
		return w.unprovenLocked(ctx, st, "resend_error")
	}
	switch out.Kind {
	case RedeliveredSent:
		slog.Warn("prompt never reached the pane (empty composer, no echo in scrollback); re-delivered it", "run", st.run, "turn", st.turn, "bot", bot.Name)
		return resendResult{kind: resendSent}
	case RedeliveredUnverified:
		slog.Warn("prompt re-delivered without lossless evidence", "run", st.run, "turn", st.turn)
		return resendResult{kind: resendSent}
	case RedeliveredNotAttempted:
		if err := w.refundResend(ctx, st.turn); err != nil {
			resendCannotTell(st.turn, err)
			return resendResult{kind: resendRefundOwed}
		}
		slog.Warn("re-delivery was not attempted; the resend budget is given back", "run", st.run, "turn", st.turn, "reason", out.Reason)
		return resendResult{kind: resendBlocked, why: out.Reason, retry: out.Retry}
	case RedeliveredUnproven:
	}
	slog.Warn("re-delivery could not be proven either", "run", st.run, "turn", st.turn, "reason", out.Reason)
	return w.unprovenLocked(ctx, st, out.Reason)
}

func (w *StallWatch) unprovenLocked(ctx context.Context, st *stallState, why string) resendResult {
	if err := w.markUnprovenLocked(ctx, st, why); err != nil {
		slog.Warn("could not record an unproven resend as unknown delivery; owed, the turn is not failed meanwhile", "turn", st.turn, "error", err)
		return resendResult{kind: resendUnprovenOwed, why: why}
	}
	return resendResult{kind: resendUnproven}
}

func (w *StallWatch) markUnprovenLocked(ctx context.Context, st *stallState, why string) error {
	text := fmt.Sprintf("（畫面上完全沒有這則訊息，已自動重打一次，但證明不了有送出（%s）：字可能還留在輸入框裡，也可能已經被收下、排在後面。"+
		"這一則先記成「送達不明」，不判失敗。請到終端看一下——還在框裡就按 Enter 或清掉；已經在跑就等它回完。）", why)
	var added *db.Message
	err := w.d.DB.Write(ctx, func(q db.CoreConn) error {
		added = nil
		res, err := q.ExecContext(ctx, sqlResendUnproven, st.turn)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		turn, err := db.Fetch[db.Turn](ctx, q, st.turn)
		if err != nil {
			return err
		}
		if turn == nil {
			return fmt.Errorf("turn %s not found", st.turn)
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &st.turn, Role: "system", Content: text, Source: "system"})
		added = &m
		return err
	})
	if err != nil || added == nil {
		return err
	}
	w.d.Host.EmitMessageAdded(ctx, st.bot, *added)
	w.d.Host.EmitTurn(ctx, st.turn)
	w.d.Host.ArmLateProof(st.run, st.bot, st.turn)
	return nil
}
