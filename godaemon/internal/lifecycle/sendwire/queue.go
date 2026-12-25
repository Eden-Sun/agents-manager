package sendwire

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

const unwiredGateRecheck = 30 * time.Second

type queueGates struct{ w *Wiring }

func (g queueGates) AgyRecover(ctx context.Context, bot ports.BotID, turn db.Turn) (bool, error) {
	return g.w.AgyInsert.Recover(ctx, bot, turn)
}

func (g queueGates) AcceptResumeMenu(ctx context.Context, run db.Run) (bool, error) {
	return g.w.Resume.AcceptIfShown(ctx, run)
}

func (g queueGates) ResumeGate(ctx context.Context, bot db.Bot, run db.Run, conv string) queue.ResumeWait {
	expected, left, waiting := resumeGate(g).Check(ctx, bot, run, conv)
	return queue.ResumeWait{Waiting: waiting, Expected: expected, Left: left}
}

func (g queueGates) WithdrawUnlessResumed(ctx context.Context, turn db.Turn, run db.Run) (bool, error) {
	return g.w.Nudger.WithdrawUnlessResumed(ctx, turn, run)
}

func (g queueGates) AgyInsert(ctx context.Context, bot db.Bot, run db.Run, current, turn db.Turn) error {
	return g.w.AgyInsert.Insert(ctx, bot, run, current, turn)
}

func (g queueGates) AgyRestoreBusy(ctx context.Context, run db.Run) error {
	return agyBusy(g).Restore(ctx, run)
}

func (g queueGates) AgyHoldsBusy(run ports.RunID, turn ports.TurnID) bool {
	busy := g.w.ext().AgyBusy
	return busy == nil || busy.Holds(run, turn)
}

func (g queueGates) InterruptGraceLeft(ctx context.Context, bot db.Bot, run db.Run, conv string) (time.Duration, bool) {
	return stopBridge(g).Hold(ctx, bot, run, conv)
}

func (g queueGates) RelayQueueDenial(ctx context.Context, turn ports.TurnID) (*string, error) {
	denial := g.w.ext().RelayQueueDenial
	if denial == nil {
		return nil, unwired("relay queue denial")
	}
	return denial(ctx, turn)
}

func claudeReport(r observed.Report) queue.ClaudeReport {
	switch r {
	case observed.ReportIdle:
		return queue.ClaudeIdle
	case observed.ReportWorking:
		return queue.ClaudeWorking
	case observed.NoReceipt:
		return queue.ClaudeNoReceipt
	case observed.ReportUnknown:
	}
	return queue.ClaudeUnknown
}

func (g queueGates) ClaudeWorkingReport(ctx context.Context, run db.Run) queue.ClaudeReport {
	tracker := g.w.ext().Observed
	if tracker == nil {
		return queue.ClaudeUnknown
	}
	r, err := tracker.ClaudeWorkingReport(ctx, run)
	if err != nil {
		return queue.ClaudeUnknown
	}
	return claudeReport(r)
}

func (g queueGates) PaneIdle(ctx context.Context, run db.Run) (bool, error) {
	if run.PaneID == nil {
		return false, nil
	}
	c, err := g.w.clientForRun(ctx, run)
	if err != nil {
		return false, err
	}
	a, err := c.AgentGet(ctx, *run.PaneID)
	if err != nil || a == nil {
		return false, err
	}
	status := a.AgentStatus.Normalized()
	return status == herdr.StatusIdle ||
		status == herdr.StatusWorking && g.ClaudeWorkingReport(ctx, run) == queue.ClaudeIdle, nil
}

func (g queueGates) IdleReceiptState(ctx context.Context, q db.CoreConn, run db.Run) (queue.ClaudeReport, error) {
	tracker := g.w.ext().Observed
	if tracker == nil {
		return queue.ClaudeUnknown, unwired("claude idle receipt")
	}
	r, err := tracker.IdleReceiptState(ctx, q, run)
	return claudeReport(r), err
}

func (g queueGates) PaneReadyForPrompt(ctx context.Context, bot db.Bot, run db.Run, conv string) error {
	return g.w.Guards.PaneReadyForPrompt(ctx, bot, run, conv)
}

type queueDelivery struct{ w *Wiring }

func (d queueDelivery) ClientForRun(ctx context.Context, run db.Run) (queue.RunClient, error) {
	c, err := d.w.clientForRun(ctx, run)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (d queueDelivery) DeliverQueuedPrompt(ctx context.Context, client queue.RunClient, run db.Run, bot db.Bot, text string, waitedForLog bool) (queue.Delivered, error) {
	c, err := d.w.own(client)
	if err != nil {
		return queue.Delivered{}, err
	}
	return d.w.Delivery.DeliverPrompt(ctx, c, run, bot, text, false, waitedForLog)
}

func (d queueDelivery) ReadVisible(ctx context.Context, client queue.RunClient, pane string, lines int) (string, error) {
	c, err := d.w.own(client)
	if err != nil {
		return "", err
	}
	return c.ReadVisible(ctx, pane, uint32(max(lines, 0)))
}

func (d queueDelivery) ExecutionTarget(ctx context.Context, client queue.RunClient, run db.Run, _ db.Bot) (string, error) {
	c, err := d.w.own(client)
	if err != nil {
		return "", err
	}
	return c.executionTarget(ctx, run)
}

func (d queueDelivery) AgentSendKeys(ctx context.Context, client queue.RunClient, target string, keys []string) error {
	c, err := d.w.own(client)
	if err != nil {
		return err
	}
	return c.AgentSendKeys(ctx, target, keys)
}

type afterDelivery struct{ w *Wiring }

func (a afterDelivery) ArmStallAndProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	a.w.armStall(ctx, run, bot, turn)
	a.w.armProgress(ctx, run, bot, turn)
}

func (a afterDelivery) WatchLateProof(run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	a.w.env.Late.Arm(run, bot, turn)
}

func (a afterDelivery) MarkComposerWarning(run ports.RunID) bool {
	mark := a.w.ext().MarkComposerWarning
	return mark != nil && mark(run)
}

type runHooks struct{ w *Wiring }

func (h runHooks) RestartInProgress(bot ports.BotID) bool {
	return h.w.env.Holds.InProgress(bot)
}

func (h runHooks) NoteRunGone(ctx context.Context, bot ports.BotID, why string) {
	if note := h.w.ext().NoteRunGone; note != nil {
		note(ctx, bot, why)
		return
	}
	slog.Warn("go-p3 送達接線：note_run_gone 尚未接上，等待中的 prompt 未通知", "bot", bot, "why", why)
}

func (h runHooks) FailInFlightOrOwe(ctx context.Context, run ports.RunID, note string) error {
	s := h.w.ext().Stop
	if s == nil {
		return unwired("stop service")
	}
	return s.FailInFlightOrOwe(ctx, run, note)
}

func (h runHooks) ScheduleReconcileSettle(run ports.RunID, stuck string) {
	if schedule := h.w.ext().ScheduleReconcileSettle; schedule != nil {
		schedule(run, stuck)
		return
	}
	slog.Warn("go-p3 送達接線：run_state settle 尚未接上", "run", run, "stuck", stuck)
}

func (h runHooks) UnwatchRunPane(ctx context.Context, host ports.HostID, run db.Run) {
	if unwatch := h.w.ext().UnwatchRunPane; unwatch != nil {
		unwatch(ctx, host, run)
	}
}

func (h runHooks) RunExited(run ports.RunID, reason string, proof queue.ExitProof) {
	if exited := h.w.ext().RunExited; exited != nil {
		exited(run, reason, proof)
	}
}

type quotaHold struct{ w *Wiring }

func (q quotaHold) TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error) {
	try := q.w.ext().Quota.TryLimitHitForBot
	if try == nil {
		return nil, unwired("quota limit lookup")
	}
	return try(ctx, bot)
}

func (q quotaHold) RunningModel(ctx context.Context, bot db.Bot) *string {
	model := q.w.ext().Quota.RunningModel
	if model == nil {
		return nil
	}
	return model(ctx, bot)
}

func (q quotaHold) BillingIdentity(ctx context.Context, bot db.Bot) (*string, error) {
	if billing := q.w.ext().Quota.BillingIdentity; billing != nil {
		return billing(ctx, bot)
	}
	var identity *string
	err := q.w.env.Store.Read(func(c db.CoreConn) (err error) {
		identity, err = runquota.BillingIdentity(ctx, c, bot)
		return err
	})
	return identity, err
}

func (q quotaHold) LimitClearedSince(ctx context.Context, bot db.Bot, since time.Time) bool {
	cleared := q.w.ext().Quota.LimitClearedSince
	if cleared == nil {
		return false
	}
	ok, err := cleared(ctx, bot, since)
	if err != nil {
		slog.Warn("could not tell whether the limit was cleared; treating it as still held", "bot", bot.Name, "error", err)
		return false
	}
	return ok
}

func (q quotaHold) HostTarget(ctx context.Context, host ports.HostID) (string, bool) {
	target := q.w.ext().Quota.HostTarget
	if target == nil {
		return "", false
	}
	return target(ctx, host)
}

func (q quotaHold) RestoreLimitHit(ctx context.Context, host ports.HostID, base string, hit quota.LimitHit) bool {
	restore := q.w.ext().Quota.RestoreLimitHit
	return restore != nil && restore(ctx, host, base, hit)
}

func (q quotaHold) QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) string {
	base := q.w.ext().Quota.QuotaBaseForHost
	if base == nil {
		return ""
	}
	return base(ctx, host, kind, identity)
}

type sentProof struct {
	s delivery.Services
	p delivery.SentProof
}

func (p sentProof) Shows(ctx context.Context) bool { return p.s.Shows(ctx, p.p) }

type sendNowServices struct{ w *Wiring }

func typedOf(t queue.Typed) (delivery.Ready, error) {
	r, ok := t.(delivery.Ready)
	if !ok {
		return delivery.Ready{}, upstream("send-now delivery state was not built by the send wiring")
	}
	return r, nil
}

func (s sendNowServices) PrepareDelivery(ctx context.Context, client queue.RunClient, run db.Run, bot db.Bot, text string, plan queue.Plan, submitSendNow bool) (queue.Ready, *queue.Delivered) {
	c, err := s.w.own(client)
	p, ok := plan.(delivery.Plan)
	if err != nil || !ok {
		return nil, &queue.Delivered{Kind: queue.NotAttempted, Reason: "host_unreadable", Retry: true}
	}
	if submitSendNow {
		p = p.SubmittingWith(delivery.SubmitSendNow)
	}
	ready, refused := s.w.Delivery.PrepareDelivery(ctx, c, run, bot, text, p)
	if refused != nil {
		return nil, refused
	}
	return ready, nil
}

func (s sendNowServices) TypeDeliveryText(ctx context.Context, client queue.RunClient, run db.Run, bot db.Bot, text string, ready queue.Ready) (queue.Typing, error) {
	c, err := s.w.own(client)
	if err != nil {
		return queue.Typing{}, err
	}
	r, err := typedOf(ready)
	if err != nil {
		return queue.Typing{}, err
	}
	t, err := s.w.Delivery.TypeText(ctx, c, run, bot, text, r)
	if err != nil || !t.Ready {
		return queue.Typing{Done: t.Done}, err
	}
	return queue.Typing{Typed: t.Typed, Done: t.Done}, nil
}

func (s sendNowServices) PressSubmit(ctx context.Context, client queue.RunClient, typed queue.Typed) error {
	c, err := s.w.own(client)
	if err != nil {
		return err
	}
	r, err := typedOf(typed)
	if err != nil {
		return err
	}
	return delivery.PressSubmit(ctx, c, r)
}

func (s sendNowServices) RetrySubmitReady(ctx context.Context, client queue.RunClient, kind, text string, typed queue.Typed) (bool, error) {
	c, err := s.w.own(client)
	if err != nil {
		return false, err
	}
	r, err := typedOf(typed)
	if err != nil {
		return false, err
	}
	return s.w.Delivery.RetrySubmitReady(ctx, c, kind, text, r)
}

func (s sendNowServices) SendNowLanded(ctx context.Context, client queue.RunClient, run db.Run, bot db.Bot, text string, typed queue.Typed) queue.Landed {
	c, err := s.w.own(client)
	if err != nil {
		return queue.Landed{Kind: queue.LandedUnknown}
	}
	r, err := typedOf(typed)
	if err != nil {
		return queue.Landed{Kind: queue.LandedUnknown}
	}
	landed, d := s.w.Delivery.SubmitLanded(ctx, c, run, bot, text, r)
	switch landed {
	case delivery.LandedYes:
		return queue.Landed{Kind: queue.LandedYes, Delivered: d}
	case delivery.LandedNo:
		return queue.Landed{Kind: queue.LandedNo, Delivered: d}
	case delivery.LandedUnknown:
	}
	return queue.Landed{Kind: queue.LandedUnknown, Delivered: d}
}

func (s sendNowServices) ConfirmSendNow(ctx context.Context, client queue.RunClient, run db.Run, bot db.Bot, text string, typed queue.Typed) (queue.Delivered, error) {
	c, err := s.w.own(client)
	if err != nil {
		return queue.Delivered{}, err
	}
	r, err := typedOf(typed)
	if err != nil {
		return queue.Delivered{}, err
	}
	return s.w.Delivery.ConfirmSubmitted(ctx, c, run, bot, text, r)
}

func (s sendNowServices) SentProofOf(typed queue.Typed, text string) queue.SentProof {
	r, err := typedOf(typed)
	if err != nil {
		return nil
	}
	p, ok := delivery.SentProofOf(r, text)
	if !ok {
		return nil
	}
	return sentProof{s: s.w.Delivery, p: p}
}

type stopBridge struct{ w *Wiring }

func (b stopBridge) HoldOf(bot ports.BotID) (time.Time, bool) {
	s := b.w.ext().Stop
	if s == nil {
		return time.Time{}, false
	}
	return s.HoldOf(bot)
}

func (b stopBridge) Hold(ctx context.Context, bot db.Bot, run db.Run, conv string) (time.Duration, bool) {
	s := b.w.ext().Stop
	if s == nil {
		return unwiredGateRecheck, true
	}
	return s.Hold(ctx, bot, run, conv)
}

func (b stopBridge) SettleLocked(ctx context.Context, bot ports.BotID, evidence stop.Evidence) error {
	s := b.w.ext().Stop
	if s == nil {
		return unwired("stop service")
	}
	return s.SettleLocked(ctx, bot, evidence)
}

func (b stopBridge) Owes(bot ports.BotID, turn ports.TurnID) bool {
	s := b.w.ext().Stop
	return s != nil && s.Owes(bot, turn)
}

func (b stopBridge) CloseTurn(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string) error {
	s := b.w.ext().Stop
	if s == nil {
		return unwired("stop service")
	}
	return s.CloseTurn(ctx, bot, run, turn, note)
}

func (b stopBridge) UnconfirmedSendNow(bot ports.BotID, run ports.RunID, turn ports.TurnID, proof stop.SentProof) {
	if s := b.w.ext().Stop; s != nil {
		s.UnconfirmedSendNow(bot, run, turn, proof)
		return
	}
	slog.Warn("go-p3 送達接線：stop 尚未接上，未確認的插隊送出沒有記帳", "bot", bot, "run", run, "turn", turn)
}

func (b stopBridge) SendNowInterrupted(ctx context.Context, bot ports.BotID, run ports.RunID, turn, next ports.TurnID) error {
	s := b.w.ext().Stop
	if s == nil {
		return unwired("stop service")
	}
	return s.SendNowInterrupted(ctx, bot, run, turn, next)
}

func (b stopBridge) OweDelivery(bot ports.BotID, next ports.TurnID, record *stop.DeliveryRecord, at string) {
	if s := b.w.ext().Stop; s != nil {
		s.OweDelivery(bot, next, record, at)
		return
	}
	slog.Warn("go-p3 送達接線：stop 尚未接上，插隊送出的送達結果沒有記帳", "bot", bot, "turn", next)
}
