package sendwire

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorowned"
)

const (
	liveScreenRows      = 60
	agyPermissionReason = "dialog_open"
	agyPermissionLabel  = "agy 等待工具權限確認：到「終端」分頁回答"
)

type promptHosts struct{ w *Wiring }

func (h promptHosts) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	return h.w.current(ctx, fence)
}

func (h promptHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	run := h.w.ext().RunIfCurrent
	if run == nil {
		return false, nil
	}
	return run(ctx, fence, fn)
}

type promptRuns struct{ w *Wiring }

func (r promptRuns) ClientForRun(ctx context.Context, run db.Run) (prompt.Client, error) {
	c, err := r.w.clientForRun(ctx, run)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (r promptRuns) PaneTargetStale(ctx context.Context, c prompt.Client, run db.Run) bool {
	p, err := asClient(c)
	return err != nil || p.targetStale(ctx, run)
}

func (r promptRuns) ExecutionTarget(ctx context.Context, c prompt.Client, run db.Run, _ db.Bot) (string, error) {
	p, err := asClient(c)
	if err != nil {
		return "", err
	}
	return p.executionTarget(ctx, run)
}

type messageBridge struct{ w *Wiring }

func (m messageBridge) Insert(ctx context.Context, n messages.NewMessage) (db.Message, error) {
	svc := m.w.ext().Messages
	if svc == nil {
		return db.Message{}, unwired("messages service")
	}
	return svc.Insert(ctx, n)
}

func (m messageBridge) EmitMessageAdded(ctx context.Context, bot ports.BotID, msg db.Message) {
	if svc := m.w.ext().Messages; svc != nil {
		svc.EmitMessageAdded(ctx, bot, msg)
		return
	}
	if err := m.w.env.Events.Emit(ctx, "message_added", map[string]any{"bot_id": bot, "message": msg}); err != nil {
		slog.Warn("could not emit message_added", "bot", bot, "error", err)
	}
}

func (m messageBridge) EmitTurn(ctx context.Context, turn ports.TurnID) { m.w.emitTurn(ctx, turn) }

func (m messageBridge) TurnChanged(ctx context.Context, turn ports.TurnID) error {
	if svc := m.w.ext().Messages; svc != nil {
		return svc.TurnChanged(ctx, turn)
	}
	if turns := m.w.env.RT.TurnEvents; turns != nil {
		return turns.TurnChanged(ctx, turn)
	}
	return unwired("turn events")
}

func (m messageBridge) EmitBotStatus(ctx context.Context, bot ports.BotID) { m.w.botStatus(ctx, bot) }

func (m messageBridge) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	sink := m.w.env.RT.EventSink
	if sink == nil {
		return unwired("event sink")
	}
	return sink.BotStatusChanged(ctx, bot)
}

func (w *Wiring) emitTurn(ctx context.Context, turn ports.TurnID) {
	if err := (messageBridge{w}).TurnChanged(ctx, turn); err != nil {
		slog.Warn("could not publish the turn change", "turn", turn, "error", err)
	}
}

func (w *Wiring) botStatus(ctx context.Context, bot ports.BotID) {
	if err := (messageBridge{w}).BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("could not publish the bot status change", "bot", bot, "error", err)
	}
}

func (w *Wiring) armStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if arm := w.ext().ArmStall; arm != nil {
		arm(ctx, run, bot, turn)
	}
}

func (w *Wiring) armProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if arm := w.ext().ArmProgress; arm != nil {
		arm(ctx, run, bot, turn)
	}
}

type watchers struct{ w *Wiring }

func (a watchers) ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	a.w.armStall(ctx, run, bot, turn)
}

func (a watchers) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	a.w.armProgress(ctx, run, bot, turn)
}

func (a watchers) ArmLateProof(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	a.w.Late.Arm(run, bot, turn)
}

type dangerousRm struct{ w *Wiring }

func (d dangerousRm) NotifyOnce(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm) {
	d.w.DangerousRm.NotifyOnce(ctx, run, rm)
}

func (d dangerousRm) ScheduleFlushQueued(bot ports.BotID) { d.w.Queue.ScheduleFlushQueued(bot) }

type agyDialogs struct{ w *Wiring }

func (a agyDialogs) BlockingDialog(screen string) (string, string, bool) {
	dialog := a.w.ext().AgyDialog
	if dialog == nil {
		return "agy_dialog_unreadable", "", true
	}
	return dialog(screen)
}

func (a agyDialogs) ToolConfirmationPending(run ports.RunID) (string, string, bool) {
	busy := a.w.ext().AgyBusy
	if busy == nil || !busy.ToolConfirmationPending(run) {
		return "", "", false
	}
	return agyPermissionReason, agyPermissionLabel, true
}

func (a agyDialogs) AgentPromptReason(kind, plain string) (string, bool) {
	return a.w.Guards.AgentPromptDialogReason(kind, plain)
}

type grokTrust struct{ w *Wiring }

func (g grokTrust) PretrustForStart(ctx context.Context, bot db.Bot, host, cwd string) []string {
	return g.w.Trust.PretrustGrok(ctx, bot, host, cwd)
}

func (g grokTrust) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	hosts := g.w.env.RT.HostRuntime
	if hosts == nil {
		return nil, unwired("host runtime")
	}
	return hosts.CurrentFence(ctx, host)
}

func (g grokTrust) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	home := g.w.ext().HostHome
	if home == nil {
		return "", unwired("remote host home")
	}
	return home(ctx, fence)
}

func (g grokTrust) identityEnv(ctx context.Context, host, name string) (map[string]string, bool) {
	cfg := g.w.env.RT.ConfigReader
	if cfg == nil {
		return nil, false
	}
	id, err := cfg.Identity(ctx, ports.HostID(host), name)
	if err != nil || id == nil {
		return nil, false
	}
	return id.Env, true
}

type codexScreens struct{ w *Wiring }

func (c codexScreens) ObserveScreen(ctx context.Context, run db.Run, screen string) {
	if observe := c.w.ext().ObserveCodexScreen; observe != nil {
		observe(ctx, run, screen)
	}
}

func (c codexScreens) ObserveHookReview(ctx context.Context, run db.Run, screen string) {
	codexNotices(c).ObserveHookReview(ctx, run, screen)
}

func (c codexScreens) ObserveBanner(ctx context.Context, run db.Run, shown bool) {
	codexNotices(c).ObserveBanner(ctx, run, shown)
}

func (c codexScreens) ClosePicker(ctx context.Context, client prompt.Client, pane string) bool {
	a, err := c.w.applier(client)
	return err == nil && a.ClosePicker(ctx, pane)
}

type agyBusy struct{ w *Wiring }

func (a agyBusy) Restore(ctx context.Context, run db.Run) error {
	busy := a.w.ext().AgyBusy
	if busy == nil {
		return unwired("agy busy tracker")
	}
	return busy.Restore(ctx, run)
}

func (a agyBusy) WaitingOnBackground(run ports.RunID, turn ports.TurnID) bool {
	busy := a.w.ext().AgyBusy
	if busy == nil {
		return true
	}
	_, waiting := busy.WaitingOnBackground(run, turn)
	return waiting
}

func (a agyBusy) WaitingReportedAt(run ports.RunID, turn ports.TurnID) (int64, bool) {
	busy := a.w.ext().AgyBusy
	if busy == nil {
		return 0, false
	}
	state, waiting := busy.WaitingOnBackground(run, turn)
	return state.ReportedAt, waiting
}

func (a agyBusy) NoteInserted(run ports.RunID) {
	if busy := a.w.ext().AgyBusy; busy != nil {
		busy.NoteInserted(run)
	}
}

type agyServices struct{ w *Wiring }

func (a agyServices) ModelUnlisted(ctx context.Context, bot db.Bot, host, model string) bool {
	unlisted := a.w.ext().AgyModelUnlisted
	return unlisted == nil || unlisted(ctx, bot, host, model)
}

func (a agyServices) BlockingDialog(screen string) (string, bool) {
	return agyScreen(a).BlockingDialog(screen)
}

func (a agyServices) IsBusy(screen string) bool { return agyscreen.IsBusy(screen) }

type agyImages struct{ w *Wiring }

func (a agyImages) Begin(ctx context.Context, bot ports.BotID, turn ports.TurnID, conv string) error {
	begin := a.w.ext().AgyImagesBegin
	if begin == nil {
		return unwired("agy images collect")
	}
	return begin(ctx, bot, turn, conv)
}

type apiBots struct{ w *Wiring }

func (a apiBots) APINativePromptTTL(ctx context.Context, bot ports.BotID, text, crid string, ttl int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	send := a.w.ext().APINativePromptTTL
	if send == nil {
		return ports.PromptOut{}, unwired("api bot runtime")
	}
	return send(ctx, bot, text, crid, ttl, attachments, replyJSON)
}

func (a apiBots) APINativePrompt(ctx context.Context, bot ports.BotID, text, crid string) error {
	send := a.w.ext().APINativePrompt
	if send == nil {
		return unwired("api bot runtime")
	}
	return send(ctx, bot, text, crid)
}

func (w *Wiring) ledgerAutoIngest(ctx context.Context) bool {
	auto := w.ext().LedgerAutoIngest
	return auto != nil && auto(ctx)
}

type shares struct{ w *Wiring }

func (s shares) ResolveShareToken(ctx context.Context, token string) (*string, error) {
	return sharecore.ResolveShare(ctx, s.w.env.Store, token)
}

func (s shares) TouchShare(ctx context.Context, bot ports.BotID) {
	sharecore.TouchShare(ctx, s.w.env.Store, bot)
}

type handoffs struct{ w *Wiring }

func (h handoffs) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	return h.w.RefuseHandedOff(ctx, bot)
}

type idleWake struct{ w *Wiring }

func (i idleWake) IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) error {
	wake := i.w.ext().IdleWakeLocked
	if wake == nil {
		return unwired("supervisor idle sleep")
	}
	return wake(ctx, bot, why)
}

type attachments struct{ w *Wiring }

func (a attachments) Resolve(ctx context.Context, bot ports.BotID, ids []string) ([]prompt.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	attach := a.w.ext().Attachments
	if attach == nil {
		return nil, unwired("attachments")
	}
	return attach.Resolve(ctx, bot, ids)
}

func (a attachments) Bind(ctx context.Context, msgID string, files []prompt.Attachment) error {
	if len(files) == 0 {
		return nil
	}
	attach := a.w.ext().Attachments
	if attach == nil {
		return unwired("attachments")
	}
	return attach.Bind(ctx, msgID, files)
}

func (a attachments) DeliverText(text string, files []prompt.Attachment) string {
	attach := a.w.ext().Attachments
	if len(files) == 0 || attach == nil {
		return text
	}
	return attach.DeliverText(text, files)
}

func (a attachments) BindTx(ctx context.Context, q db.CoreConn, msgID string, files []prompt.Attachment) error {
	if len(files) == 0 {
		return nil
	}
	attach := a.w.ext().AttachTx
	if attach == nil {
		return unwired("attachments")
	}
	return attach.BindTx(ctx, q, msgID, files)
}

type replyComposer struct{ w *Wiring }

func (r replyComposer) Compose(text string, replyJSON *string) string {
	compose := r.w.ext().ReplyCompose
	if replyJSON == nil || compose == nil {
		return text
	}
	return compose(text, replyJSON)
}

type ownership struct{ w *Wiring }

func (o ownership) OwnsBot(ctx context.Context, bot db.Bot) (bool, error) {
	var owned *supervisorowned.Owned
	if err := o.w.env.Store.Read(func(q db.CoreConn) (err error) {
		owned, err = supervisorowned.Load(ctx, q)
		return err
	}); err != nil {
		return false, err
	}
	return owned.Owns(bot), nil
}

type sendNowConfig struct{ w *Wiring }

func (s sendNowConfig) CodexInstantInterrupt(ctx context.Context) bool {
	on := s.w.ext().CodexInstantInterrupt
	return on != nil && on(ctx)
}

func (s sendNowConfig) AgySendNowSteer(ctx context.Context) bool {
	on := s.w.ext().AgySendNowSteer
	return on != nil && on(ctx)
}

func (s sendNowConfig) CodexRunningVersion(run db.Run) *string {
	v, ok := codexupdate.RunningVersionOr(run.ID, run.CliVersion)
	if !ok {
		return nil
	}
	return &v
}

type composerDraft struct{ w *Wiring }

func (d composerDraft) Clear(ctx context.Context, c prompt.Client, run db.Run, bot db.Bot, expect string, interrupting bool) error {
	p, err := asClient(c)
	if err != nil {
		return err
	}
	return d.w.Draft.Clear(ctx, p, run, bot, expect, interrupting)
}

func (d composerDraft) WithDraft(ctx context.Context, c prompt.Client, run db.Run, bot db.Bot, cause error) error {
	p, err := asClient(c)
	if err != nil {
		return cause
	}
	return d.w.Draft.WithDraft(ctx, p, run, bot, cause)
}

type deliveryExec struct{ w *Wiring }

func (d deliveryExec) PlanDelivery(ctx context.Context, c prompt.Client, run db.Run, bot db.Bot, deliver string, sendNowActive bool) (delivery.Plan, *delivery.Delivered, error) {
	p, err := asClient(c)
	if err != nil {
		return delivery.Plan{}, nil, err
	}
	plan, refused := d.w.Delivery.PlanDelivery(ctx, p, run, bot, deliver, sendNowActive, false)
	return plan, refused, nil
}

func (d deliveryExec) ExecuteDelivery(ctx context.Context, c prompt.Client, run db.Run, bot db.Bot, deliver string, plan delivery.Plan) (delivery.Delivered, error) {
	p, err := asClient(c)
	if err != nil {
		return delivery.Delivered{}, err
	}
	return d.w.Delivery.ExecuteDelivery(ctx, p, run, bot, deliver, plan)
}

type nudgeServices struct{ w *Wiring }

func (n nudgeServices) IdentityConfigDir(ctx context.Context, host string, identity *string) (string, error) {
	dir := n.w.ext().IdentityConfigDir
	if dir == nil {
		return "", unwired("identity config dir")
	}
	return dir(ctx, host, identity)
}

func (n nudgeServices) QueueNudge(ctx context.Context, conv, bot, text, crid, from string) (string, error) {
	return n.w.Orchestrator.QueueNudge(ctx, conv, bot, text, crid, from)
}

func (n nudgeServices) ScheduleQueueFlush(bot ports.BotID) { n.w.Queue.ScheduleFlushQueued(bot) }

type lazyQueue struct{ w *Wiring }

func (q lazyQueue) RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error) {
	return q.w.Queue.RevokeQueuedTurn(ctx, turn, why)
}

func (q lazyQueue) ScheduleFlushQueued(bot ports.BotID) { q.w.Queue.ScheduleFlushQueued(bot) }

func (q lazyQueue) ScheduleFlushRetry(bot ports.BotID, after time.Duration) {
	q.w.Queue.ScheduleFlushRetry(bot, after)
}

func (q lazyQueue) PutBack(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error {
	return q.w.Queue.PutBack(ctx, bot, conv, turn, reason, waitKey)
}

func (q lazyQueue) ReleaseClaim(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error {
	return q.w.Queue.ReleaseClaim(ctx, bot, turn, until)
}

type paneScreens struct{ c *paneClient }

func (p paneScreens) Read(ctx context.Context, pane string) (string, error) {
	return p.c.ReadVisible(ctx, pane, liveScreenRows)
}

func (p paneScreens) ReadStyled(ctx context.Context, pane string) (live.Snapshot, error) {
	r, err := p.c.herdr().PaneReadANSI(ctx, p.c.fence, p.c.session, pane, ports.PaneReadVisible, liveScreenRows)
	if err == nil {
		return live.Snapshot{Text: r.Text, Format: r.Format}, nil
	}
	if !composer.AnsiUnsupported(err) {
		return live.Snapshot{}, err
	}
	plain, err := p.Read(ctx, pane)
	if err != nil {
		return live.Snapshot{}, err
	}
	return live.Snapshot{Text: plain, Format: "plain"}, nil
}

func (p paneScreens) SendText(ctx context.Context, pane, text string) error {
	return p.c.PaneSendText(ctx, pane, text)
}

func (p paneScreens) SendKey(ctx context.Context, pane, key string) error {
	return p.c.PaneSendKeys(ctx, pane, []string{key})
}

func (w *Wiring) applier(c prompt.Client) (*live.Applier, error) {
	p, err := asClient(c)
	if err != nil {
		return nil, err
	}
	return &live.Applier{
		Screens: paneScreens{p}, Pace: w.pace, MigrationPrompt: tuiprompts.IsCodexModelMigrationPrompt, HookReviewOpen: delivery.ReviewOpen,
		Busy: func(screen string) bool { return poller.PaneStillBusy(w.env.RT.CaptureParser, screen) },
	}, nil
}

type codexLive struct{ w *Wiring }

func (c codexLive) Apply(ctx context.Context, client prompt.Client, pane string, bot live.Settings, wasFast *bool, fields []string, runningVersion, defaultEffort string) (live.CodexRuntime, error) {
	a, err := c.w.applier(client)
	if err != nil {
		return live.CodexRuntime{}, err
	}
	return a.Apply(ctx, pane, bot, wasFast, fields, runningVersion, defaultEffort)
}

func (c codexLive) ApplyFastDuringTurn(ctx context.Context, client prompt.Client, pane string, bot live.Settings, wasFast *bool) (live.CodexRuntime, error) {
	a, err := c.w.applier(client)
	if err != nil {
		return live.CodexRuntime{}, err
	}
	return a.ApplyFastDuringTurn(ctx, pane, bot, wasFast)
}

func (c codexLive) InterruptForApply(ctx context.Context, client prompt.Client, pane string) error {
	a, err := c.w.applier(client)
	if err != nil {
		return err
	}
	return a.InterruptForApply(ctx, pane)
}

func (c codexLive) SendResume(ctx context.Context, client prompt.Client, pane string) error {
	a, err := c.w.applier(client)
	if err != nil {
		return err
	}
	return a.SendResume(ctx, pane)
}

func (c codexLive) ModelDefaultEffort(ctx context.Context, bot db.Bot, runtimeModel *string) string {
	models := c.w.ext().Models
	if models == nil {
		return ""
	}
	host, err := c.w.botHost(ctx, bot.ID)
	if err != nil {
		return ""
	}
	return live.ModelDefaultEffort(models, string(host), str(bot.Identity), str(bot.Model), str(runtimeModel))
}

func (c codexLive) RunningVersion(run db.Run) string {
	v, _ := codexupdate.RunningVersionOr(run.ID, run.CliVersion)
	return v
}

type maintenance struct{ w *Wiring }

func (maintenance) PortMode() ports.Mode { return ports.ModeReplay }

func (m maintenance) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	port := m.w.env.RT.Maintenance
	if port == nil {
		return nil, &ports.WindowUnreadable{Resource: "maintenance", Error: "maintenance port is not wired"}, nil
	}
	return port.WindowHeld(ctx)
}

var (
	_ queue.Interruption = stopBridge{}
	_ prompt.Flushes     = lazyQueue{}
)

type keepWarmNote struct{ w *Wiring }

func (k keepWarmNote) NotePrompt(ctx context.Context, bot ports.BotID, crid string) {
	if other := k.w.env.KeepWarm; other != nil {
		if kw := other(); kw != nil {
			kw.NotePrompt(ctx, bot, crid)
			return
		}
	}
	k.w.KeepWarm.NotePrompt(ctx, bot, crid)
}

type draftPanes struct{}

type refusedPane struct{ err error }

func (r refusedPane) ReadSnapshot(context.Context, string, string, uint32) (composerdraft.Read, error) {
	return composerdraft.Read{}, r.err
}

func (r refusedPane) SendKeys(context.Context, string, []string) error { return r.err }

func (r refusedPane) PaneSize(context.Context, string) (uint32, bool, error) { return 0, false, r.err }

func (draftPanes) DraftPane(c prompt.Client) composerdraft.Pane {
	p, err := asClient(c)
	if err != nil {
		return refusedPane{err: err}
	}
	return p
}
