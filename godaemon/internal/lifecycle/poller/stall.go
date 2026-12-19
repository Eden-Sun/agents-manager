package poller

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StallClient interface {
	Read(ctx context.Context, pane, source string, lines uint32) (string, error)
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
	SendKeys(ctx context.Context, pane string, keys []string) error
	DismissCodexCompletion(ctx context.Context, pane, kind, screen, text string) (bool, error)
	Redeliver(ctx context.Context, run db.Run, bot db.Bot, text string) (Redelivered, error)
}

type RedeliveredKind int

const (
	RedeliveredUnproven RedeliveredKind = iota
	RedeliveredSent
	RedeliveredUnverified
	RedeliveredNotAttempted
)

type Redelivered struct {
	Kind   RedeliveredKind
	Reason string
	Retry  bool
}

type StallHost interface {
	StallClient(ctx context.Context, run db.Run) (StallClient, error)
	MayType(what string) error
	HasHookActivity(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool
	ArmLateProof(run ports.RunID, bot ports.BotID, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
}

type StallDeps struct {
	CodexIdle *CodexIdleBinds
	DB        *db.CoreStore
	Clock     ports.Clock
	Locks     ports.BotLock
	Tasks     ports.BgTasks
	Gens      TimerGens
	State     StoreState
	Parser    ports.CaptureParser
	Fallback  *Fallbacker
	Host      StallHost
}

type StallWatch struct{ d StallDeps }

func NewStallWatch(d StallDeps) *StallWatch { return &StallWatch{d: d} }

type stallState struct {
	sent          []string
	sentKnown     bool
	nudged        bool
	resent        bool
	blocked       *string
	owedUnproven  *string
	owedRefund    bool
	run           ports.RunID
	bot           ports.BotID
	turn          ports.TurnID
	gen, deadline uint64
}

type stallRound int

const (
	stallDone stallRound = iota
	stallUnsure
	stallReplaced
)

func secs(n uint64) time.Duration { return time.Duration(n) * time.Second }

func (w *StallWatch) CancelStall(_ context.Context, run ports.RunID) { w.d.Gens.Cancel(run) }

func (w *StallWatch) isAPI(ctx context.Context, bot ports.BotID) bool {
	b, err := w.d.State.Bot(ctx, bot)
	return err == nil && b != nil && kinds.IsAPI(b.Kind)
}

func (w *StallWatch) deadlineFor(ctx context.Context, bot ports.BotID) uint64 {
	var host string
	err := w.d.DB.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return StallDeadlineSecs(err == nil && host != hostexec.LocalHost)
}

func (w *StallWatch) ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if w.isAPI(ctx, bot) {
		return
	}
	if w.d.CodexIdle != nil {
		w.d.CodexIdle.Reset(string(run))
	}
	st := &stallState{run: run, bot: bot, turn: turn, deadline: w.deadlineFor(ctx, bot)}
	st.gen = w.d.Gens.Arm(run)
	w.d.Tasks.Go(context.Background(), "prompt-stall", func(life context.Context) { w.watch(life, st) })
}

func (w *StallWatch) watch(ctx context.Context, st *stallState) {
	if w.d.Clock.Sleep(ctx, secs(NudgeEarlySecs)) != nil || !w.earlyNudge(ctx, st) {
		return
	}
	if w.d.Clock.Sleep(ctx, secs(st.deadline-NudgeEarlySecs)) != nil {
		return
	}
	for {
		switch w.round(ctx, st) {
		case stallReplaced:
			return
		case stallUnsure:
			if w.d.Clock.Sleep(ctx, StallRecheck) != nil {
				return
			}
			continue
		case stallDone:
		}
		w.d.Gens.Finish(st.run, st.gen)
		return
	}
}

func (w *StallWatch) lockCurrent(ctx context.Context, st *stallState) (ports.BotLockGuard, bool) {
	guard, err := w.d.Locks.LockBot(ctx, st.bot)
	if err != nil {
		return nil, false
	}
	if !w.d.Gens.IsCurrent(st.run, st.gen) {
		guard.Unlock()
		return nil, false
	}
	return guard, true
}

func (w *StallWatch) earlyNudge(ctx context.Context, st *stallState) bool {
	guard, ok := w.lockCurrent(ctx, st)
	if !ok {
		return false
	}
	defer guard.Unlock()
	nudged, err := w.nudgeLocked(ctx, st)
	if err != nil {
		slog.Debug("early nudge could not read the turn; the deadline looks again", "turn", st.turn, "error", err)
		return true
	}
	st.nudged = nudged
	return true
}

func warnStallUnsure(turn ports.TurnID, err error) {
	slog.Warn("stall watchdog cannot tell whether the prompt can still be saved; not failing the turn yet", "turn", turn, "error", err)
}

func (w *StallWatch) round(ctx context.Context, st *stallState) stallRound {
	if w.isAPI(ctx, st.bot) {
		return stallDone
	}
	unsure, stop := w.roundNudge(ctx, st)
	if stop != nil {
		return *stop
	}
	resentNow := false
	if !st.nudged && !st.resent && !unsure {
		if w.agentIsActive(ctx, st) {
			slog.Info("stall watchdog: the agent is already working on the prompt (hook activity or a live spinner); not resending", "turn", st.turn, "bot", st.bot)
			return stallDone
		}
		last, current := w.resendWithRetry(ctx, st)
		if !current {
			return stallReplaced
		}
		switch last.kind {
		case resendSent:
			resentNow = true
		case resendUnprovenOwed:
			st.owedUnproven = &last.why
		case resendUnreadable:
			unsure = true
		case resendRefundOwed:
			st.owedRefund, unsure = true, true
		case resendSkipped, resendUnproven, resendBlocked:
		}
		st.resent = resentNow
	}
	if (st.nudged || resentNow) && w.d.Clock.Sleep(ctx, secs(NudgeGraceSecs)) != nil {
		return stallReplaced
	}
	if resentNow {
		guard, ok := w.lockCurrent(ctx, st)
		if !ok {
			return stallReplaced
		}
		again, err := w.nudgeLocked(ctx, st)
		guard.Unlock()
		if err != nil {
			warnStallUnsure(st.turn, err)
			unsure = true
		} else if again && w.d.Clock.Sleep(ctx, secs(NudgeGraceSecs)) != nil {
			return stallReplaced
		}
	}
	guard, ok := w.lockCurrent(ctx, st)
	if !ok {
		return stallReplaced
	}
	defer guard.Unlock()
	if st.owedUnproven != nil {
		if err := w.markUnprovenLocked(ctx, st, *st.owedUnproven); err != nil {
			warnStallUnsure(st.turn, err)
			unsure = true
		} else {
			st.owedUnproven = nil
		}
	}
	if unsure {
		return stallUnsure
	}
	if err := w.failStalledLocked(ctx, st); err != nil {
		slog.Warn("stall watchdog failed", "turn", st.turn, "error", err)
		return stallUnsure
	}
	return stallDone
}

func (w *StallWatch) roundNudge(ctx context.Context, st *stallState) (unsure bool, stop *stallRound) {
	replaced, again := stallReplaced, stallUnsure
	guard, ok := w.lockCurrent(ctx, st)
	if !ok {
		return false, &replaced
	}
	defer guard.Unlock()
	if st.owedRefund {
		if err := w.refundResend(ctx, st.turn); err != nil {
			warnStallUnsure(st.turn, err)
			return false, &again
		}
		st.owedRefund = false
	}
	nudged, err := w.nudgeLocked(ctx, st)
	if err != nil {
		warnStallUnsure(st.turn, err)
		return true, nil
	}
	st.nudged = st.nudged || nudged
	return false, nil
}

func awaitingOurTurn(run *db.Run, turn *db.Turn, want ports.TurnID) bool {
	return run != nil && run.AgentStatus != "working" && run.AgentStatus != "blocked" &&
		turn != nil && turn.ID == want && turn.Delivery == "ok"
}

func (w *StallWatch) nudgeLocked(ctx context.Context, st *stallState) (bool, error) {
	if !st.sentKnown {
		sent, err := TurnEchoTexts(ctx, w.d.DB, st.turn)
		if err != nil {
			return false, err
		}
		st.sent, st.sentKnown = sent, true
	}
	run, err := w.d.State.Run(ctx, st.run)
	if err != nil || run == nil || run.AgentStatus == "working" || run.AgentStatus == "blocked" {
		return false, err
	}
	turn, err := w.d.State.InFlightTurn(ctx, st.run)
	if err != nil || !awaitingOurTurn(run, turn, st.turn) {
		return false, err
	}
	bot, err := w.d.State.Bot(ctx, run.BotID)
	if err != nil || bot == nil || run.PaneID == nil {
		return false, err
	}
	client, err := w.d.Host.StallClient(ctx, *run)
	if err != nil {
		return false, nil
	}
	text, err := client.ReadStyled(ctx, *run.PaneID, string(ports.PaneReadVisible), 80)
	if err != nil {
		return false, nil
	}
	i := slices.IndexFunc(st.sent, func(p string) bool { return ComposerHoldsPrompt(bot.Kind, text, p) })
	if i < 0 {
		return false, nil
	}
	if err := w.d.Host.MayType("stall nudge"); err != nil {
		slog.Warn("could not re-send Enter for an unsent prompt", "run", st.run, "error", err)
		return false, nil
	}
	ready, err := client.DismissCodexCompletion(ctx, *run.PaneID, bot.Kind, text, st.sent[i])
	if err != nil || !ready {
		return false, err
	}
	if err := client.SendKeys(ctx, *run.PaneID, []string{"Enter"}); err != nil {
		slog.Warn("could not re-send Enter for an unsent prompt", "run", st.run, "error", err)
		return false, nil
	}
	slog.Warn("prompt was still in the composer; re-sent Enter", "run", st.run, "turn", st.turn)
	return true, nil
}

func (w *StallWatch) agentIsActive(ctx context.Context, st *stallState) bool {
	run, err := w.d.State.Run(ctx, st.run)
	if err != nil || run == nil {
		return false
	}
	turn, err := w.d.State.InFlightTurn(ctx, st.run)
	if err != nil || turn == nil || turn.ID != st.turn {
		return false
	}
	if w.d.Host.HasHookActivity(ctx, st.bot, turn.CreatedAt, st.turn) {
		return true
	}
	text, ok := w.visible(ctx, *run)
	return ok && IsScreenBusy(w.d.Parser, text)
}

func (w *StallWatch) visible(ctx context.Context, run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	client, err := w.d.Host.StallClient(ctx, run)
	if err != nil {
		return "", false
	}
	text, err := client.Read(ctx, *run.PaneID, string(ports.PaneReadVisible), 60)
	return text, err == nil
}

func (w *StallWatch) failStalledLocked(ctx context.Context, st *stallState) error {
	run, err := w.d.State.Run(ctx, st.run)
	if err != nil || run == nil || run.AgentStatus == "working" || run.AgentStatus == "blocked" {
		return err
	}
	turn, err := w.d.State.InFlightTurn(ctx, st.run)
	if err != nil || !awaitingOurTurn(run, turn, st.turn) {
		return err
	}
	if w.d.Host.HasHookActivity(ctx, st.bot, turn.CreatedAt, st.turn) {
		slog.Info("prompt stall watchdog saw hook activity for this turn; not failing it", "turn", st.turn, "bot", st.bot)
		return nil
	}
	bot, err := w.d.State.Bot(ctx, st.bot)
	if err != nil {
		return err
	}
	sent, err := TurnEchoTexts(ctx, w.d.DB, st.turn)
	if err != nil {
		sent = nil
	}
	quiet := turn.PromptText != nil && IsNoReplyNotice(*turn.PromptText) || slices.ContainsFunc(sent, IsNoReplyNotice)
	fallback := func() bool {
		done, err := w.d.Fallback.TryFallback(ctx, st.run, &st.turn)
		return err == nil && done
	}
	if bot != nil && bot.Kind == "codex" {
		since := codexrollout.TurnSince(turn.CreatedAt, turn.DeliveredAt)
		if _, done := w.d.Fallback.codexRolloutOutcome(ctx, *bot, *run, sent, since); done {
			slog.Info("prompt stall watchdog saw codex rollout task_complete; attempting try_fallback", "turn", st.turn, "bot", st.bot)
			if fallback() {
				return nil
			}
		}
	}
	var snapshot *string
	var hints []string
	hasEcho := false
	if text, ok := w.visible(ctx, *run); ok {
		if IsScreenBusy(w.d.Parser, text) {
			slog.Info("prompt stall watchdog saw a live spinner on screen; not failing the turn", "turn", st.turn, "bot", st.bot)
			return nil
		}
		hints, snapshot = StallHintLines(text), &text
		if bot != nil {
			_, hasEcho = screen.SliceAfterSentEcho(bot.Kind, text, sent)
		}
	}
	if quiet && (hasEcho || run.AgentStatus == "idle") {
		slog.Info("prompt stall watchdog saw idle terminal for no-reply notice; attempting try_fallback", "turn", st.turn, "bot", st.bot, "has_echo", hasEcho)
		if fallback() {
			return nil
		}
	}
	reason := "「不需回覆」通知尚未確認送達終端。請查看終端分頁。"
	if !quiet {
		reason = StallReason(hints, st.nudged, w.deadlineFor(ctx, st.bot))
	}
	if st.resent {
		reason += fmt.Sprintf("\n（第一次送出後畫面上完全沒有這則訊息，已自動重送 %d 次，仍沒有反應。）", MaxPromptResends)
	} else if st.blocked != nil {
		reason += fmt.Sprintf("\n（畫面上完全沒有這則訊息；試著自動重送時被擋下（%s），一個字都沒打，所以沒有送出。清掉擋住的東西後請重送。）", *st.blocked)
	}
	var added *db.Message
	err = w.d.DB.Write(ctx, func(q db.CoreConn) error {
		added = nil
		res, err := turnctl.FailOn(ctx, q, st.turn, turnctl.DeliveryKeep, "重送用盡")
		if err != nil || res.Kind != turnctl.Applied {
			return err
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &st.turn, Role: "system", Content: reason, Source: "system", Snapshot: snapshot})
		added = &m
		return err
	})
	if err != nil || added == nil {
		return err
	}
	slog.Warn("prompt stalled; turn failed", "turn", st.turn, "bot", st.bot, "reason", reason)
	w.d.Host.EmitMessageAdded(ctx, st.bot, *added)
	w.d.Host.EmitTurn(ctx, st.turn)
	return nil
}
