package main

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/compaction"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func pollRunRow(r db.Run) transcript.RunRow {
	return transcript.RunRow{
		ID: r.ID, BotID: r.BotID, State: r.State, Adopted: r.Adopted, PaneID: r.PaneID, AgentName: r.AgentName,
		HerdrSession: r.HerdrSession, NativeSessionID: r.NativeSessionID, TranscriptPath: r.TranscriptPath, StartedAt: r.StartedAt,
		RuntimeIdentity: r.RuntimeIdentity, TranscriptBaselineAt: r.TranscriptBaselineAt, ResumeSessionID: r.ResumeSessionID,
	}
}

func pollBotRow(b db.Bot) transcript.BotRow {
	return transcript.BotRow{
		ID: b.ID, Name: b.Name, Kind: b.Kind, InjectHooks: b.InjectHooks, Cwd: b.Cwd, ProjectID: b.ProjectID,
		Identity: b.Identity, ManagedBy: b.ManagedBy, Model: b.Model, Effort: b.Effort,
	}
}

func (c *core) pollBot(ctx context.Context, id ports.BotID) (*db.Bot, error) {
	return poller.StoreState{Store: c.store}.Bot(ctx, id)
}

type pollEffects struct{ c *core }

func (e pollEffects) ClearTurnError(ctx context.Context, run ports.RunID, bot ports.BotID) error {
	return turnerror.Clear(ctx, e.c.store, pollStatus(e).emit, run, bot)
}

func (e pollEffects) ClientFor(ctx context.Context, run db.Run) (poller.Pane, error) {
	client, err := e.c.pollClientFor(ctx, run)
	if err != nil {
		return nil, err
	}
	return pollPane{client}, nil
}

func (e pollEffects) ObserveClaudeScreen(bot ports.BotID, text string) {
	lowpriority.ObserveScreen(bot, text, e.c.rt.Clock.Now())
}

func (e pollEffects) ObserveCompaction(_ context.Context, run ports.RunID, text string) bool {
	return e.c.lcObs.compacting.ObserveScreen(run, compacting.ScreenShows(text), e.c.rt.Clock.Now())
}

func (e pollEffects) BotStatusChanged(ctx context.Context, bot ports.BotID) {
	pollStatus(e).emit(ctx, bot)
}

func (e pollEffects) CaptureUsageNotices(ctx context.Context, bot ports.BotID, run ports.RunID) error {
	return poller.CaptureCodexUsageNotices(ctx, poller.NoticeDeps{DB: e.c.store, Banners: e.c.lcPoll.banners, Host: pollFallback(e)}, bot, run)
}

func (e pollEffects) Emit(ctx context.Context, kind string, payload map[string]any) error {
	return e.c.bus.Emit(ctx, kind, payload)
}

type pollObserved struct{ c *core }

func (o pollObserved) Begin(ctx context.Context, run db.Run, turn ports.TurnID) any {
	rt, err := o.c.lcObs.hooks.runtime()
	if err != nil {
		return nil
	}
	return rt.tracker.BeginPoll(ctx, run, turn)
}

func (o pollObserved) Observe(ctx context.Context, token any, turn ports.TurnID, kind, text string) error {
	rt, err := o.c.lcObs.hooks.runtime()
	if err != nil {
		return err
	}
	return rt.tracker.ObservePoll(ctx, token, turn, kind, text)
}

func (o pollObserved) Finish(ctx context.Context, run ports.RunID, turn ports.TurnID) (bool, error) {
	rt, err := o.c.lcObs.hooks.runtime()
	if err != nil {
		return true, nil
	}
	return rt.tracker.Finish(ctx, run, turn)
}

type pollFallback struct{ c *core }

var (
	_ poller.FallbackHost     = pollFallback{}
	_ poller.NoticeHost       = pollFallback{}
	_ poller.CodexRefreshHost = pollFallback{}
)

func (f pollFallback) RefreshCodexSession(ctx context.Context, run db.Run, bot db.Bot, turn ports.TurnID) (db.Run, bool) {
	if bot.Kind != "codex" || run.NativeSessionID != nil {
		return run, false
	}
	if _, err := f.c.lcObs.hooks.runtime(); err != nil {
		return run, false
	}
	f.c.lcPoll.codexIdle.Reset(run.ID)
	bound, ok := poller.RefreshCodexSession(ctx, f.c.store, f.c.rt.Clock, f, run, bot, turn)
	if ok {
		f.c.lcPoll.codexIdle.Forget(run.ID)
	}
	return bound, ok
}

func (f pollFallback) BindIdleCodexSession(ctx context.Context, run db.Run) (db.Run, bool) {
	if run.NativeSessionID != nil {
		return run, false
	}
	if _, err := f.c.lcObs.hooks.runtime(); err != nil {
		return run, false
	}
	bot, err := f.c.pollBot(ctx, run.BotID)
	if err != nil || bot == nil || bot.Kind != "codex" {
		return run, false
	}
	return f.c.lcPoll.codexIdle.Refresh(ctx, f.c.store, f.c.rt.Clock, f, run)
}

func (f pollFallback) CodexClient(ctx context.Context, run db.Run) (poller.CodexAgentClient, error) {
	client, err := f.c.pollClientFor(ctx, run)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (f pollFallback) TargetEpoch(fence ports.HostFence) (int64, bool) {
	return observewire.TargetEpoch(f.c.hosts.auth, fence)
}

func (f pollFallback) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return f.c.hosts.auth.RunIfCurrent(ctx, fence, fn)
}

func (f pollFallback) ConsumeResume(ctx context.Context, run db.Run, native string) error {
	rt, err := f.c.lcObs.hooks.runtime()
	if err != nil {
		return err
	}
	bot, err := f.c.pollBot(ctx, run.BotID)
	if err != nil || bot == nil {
		return err
	}
	return rt.transcript.H.ConsumeResume(ctx, pollBotRow(*bot), pollRunRow(run), native)
}

func (f pollFallback) SettleTranscript(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn) (done, known bool) {
	rt, err := f.c.lcObs.hooks.runtime()
	if err != nil {
		return false, false
	}
	return rt.transcript.SettleInFlight(ctx, pollBotRow(bot), pollRunRow(run), transcript.TurnRow{
		ID: turn.ID, RunID: turn.RunID, Status: turn.Status, Origin: turn.Origin, PromptText: turn.PromptText,
		NativeTurnID: turn.NativeTurnID, ConversationID: turn.ConversationID,
	})
}

func (f pollFallback) FallbackPane(ctx context.Context, run db.Run) (poller.FallbackPane, error) {
	client, err := f.c.pollClientFor(ctx, run)
	if err != nil {
		return nil, err
	}
	return pollFallbackPane{client}, nil
}

func (f pollFallback) AgyShouldHold(ctx context.Context, run db.Run, turn ports.TurnID, screen string) bool {
	return f.c.lcPoll.agyBusy.ShouldHold(ctx, run, turn, screen)
}

func (f pollFallback) AgyTranscript(ctx context.Context, run db.Run) (string, bool) {
	if run.NativeSessionID == nil || !transcript.AgyValidSessionID(*run.NativeSessionID) {
		return "", false
	}
	bot, err := f.c.pollBot(ctx, run.BotID)
	if err != nil || bot == nil {
		return "", false
	}
	hooks := f.c.lcObs.hooks
	host := observewire.NewTranscriptHost(hooks.transcriptDeps(hooks.resolve()))
	b, r := pollBotRow(*bot), pollRunRow(run)
	site, ok, err := host.SiteFor(ctx, b, r)
	if err != nil || !ok {
		return "", false
	}
	home, ok, err := host.AgyHome(ctx, b, r)
	if err != nil || !ok {
		return "", false
	}
	recorded := ""
	if site.IsLocal() && run.TranscriptPath != nil && strings.HasPrefix(*run.TranscriptPath, "/") {
		if info, err := f.c.rt.LocalFS.Stat(ctx, *run.TranscriptPath); err == nil && info.Mode().IsRegular() {
			recorded = *run.TranscriptPath
		}
	}
	return site.Tail(ctx, transcript.AgyPathOf(home, recorded, *run.NativeSessionID, site.IsLocal()), transcript.MaxReadBytes)
}

func (f pollFallback) CodexScreenNote(ctx context.Context, bot ports.BotID, conversation, duration string) (string, bool, error) {
	hooks := f.c.lcObs.hooks
	rt, err := hooks.runtime()
	if err != nil {
		return "", false, err
	}
	rec := compaction.Recorder{DB: f.c.store, Clock: f.c.rt.Clock, Files: f.c.rt.LocalFS, Host: observewire.NewHookHost(hooks.hookDeps(hooks.resolve(), rt.tracker, rt.asks))}
	return rec.CodexScreenNote(ctx, bot, conversation, duration)
}

func (f pollFallback) MarkCodexLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return f.c.lcErr.marks.MarkCodexLimitHit(ctx, bot, line)
}

func (f pollFallback) MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return f.c.lcErr.marks.MarkAgyLimitHit(ctx, bot, line)
}

func (f pollFallback) ShadowLimitHit(_ context.Context, bot db.Bot, run ports.RunID, line, screen string) {
	f.c.shadowLimitHit(bot, run, line, screen)
}

func (f pollFallback) InsertSystemNotice(ctx context.Context, conversation, notice string) error {
	_, err := f.c.lcPoll.messages.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: notice, Source: "system"})
	return err
}

func (f pollFallback) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	f.c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
}

func (f pollFallback) EmitTurn(ctx context.Context, turn ports.TurnID) {
	f.c.lcPoll.messages.EmitTurn(ctx, turn)
}

func (f pollFallback) EndCompacting(ctx context.Context, run ports.RunID, bot ports.BotID) {
	if f.c.lcObs.compacting.End(run) {
		f.EmitBotStatus(ctx, bot)
	}
}

func (f pollFallback) ForgetCompacting(run ports.RunID) { f.c.lcObs.compacting.End(run) }

func (f pollFallback) EmitBotStatus(ctx context.Context, bot ports.BotID) {
	pollStatus(f).emit(ctx, bot)
}

type pollTimerHost struct{ c *core }

func (h pollTimerHost) CaptureHookless(ctx context.Context, run ports.RunID) error {
	if _, err := h.c.lcObs.hooks.runtime(); err != nil {
		return err
	}
	_, err := h.c.lcPoll.hookless.CaptureLocked(ctx, run, false)
	return err
}

func (h pollTimerHost) AskAnswers(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID) error {
	rt, err := h.c.lcObs.hooks.runtime()
	if err != nil {
		return err
	}
	return rt.asks.AfterFallback(ctx, bot, run, turn)
}

func (h pollTimerHost) CaptureUsageNotices(ctx context.Context, bot ports.BotID, run ports.RunID) error {
	return pollEffects(h).CaptureUsageNotices(ctx, bot, run)
}

func (h pollTimerHost) CaptureTurnError(ctx context.Context, bot ports.BotID, run ports.RunID) error {
	return h.c.lcErr.nudges.CaptureAfterFallback(ctx, bot, run)
}
