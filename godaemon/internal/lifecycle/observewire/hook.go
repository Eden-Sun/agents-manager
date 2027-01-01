package observewire

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type WarmCompacts interface {
	LastWarmCompactAt(ctx context.Context, botID string) (*time.Time, error)
}

type DeferredPasses interface {
	ScheduleDeferredPass(host string)
}

type ProgressArmer interface {
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type ClaimChecker interface {
	CheckClaimCollision(ctx context.Context, ask hookproc.ClaimAsk) error
}

type OwedSettler interface {
	SettleOwedDeliveries(ctx context.Context, bot ports.BotID) error
}

type HostToolsTable interface {
	HostTools(ctx context.Context) map[string]tools.HostTools
}

type QuotaWriter interface {
	Set(host, key string, q quota.Quota)
}

type LimitClearer interface {
	ClearLimitHitForBotIfOlderThan(ctx context.Context, bot db.Bot, successAt time.Time) (bool, error)
}

type CodexNoticeScheduler interface {
	ScheduleCodexNoticeCapture(bot ports.BotID, run ports.RunID)
}

type PermissionObserver interface {
	ObservePermissionNotification(ctx context.Context, run db.Run, at time.Time) error
}

type AskAnswers interface {
	AfterTurnEnd(ctx context.Context, body hookrecv.HookBody, run *string, turn string) error
}

type LimitHitMarker interface {
	MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error
	MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error
	MarkMuseLimitHit(ctx context.Context, bot db.Bot, line string) error
}

type APIErrorNudger interface {
	AfterAPIStopFailure(bot ports.BotID, run ports.RunID)
}

type StatuslineModels interface {
	AdoptStatuslineModel(ctx context.Context, run db.Run, payload any)
}

type BackgroundHook interface {
	BackgroundStop(ctx context.Context, run db.Run, payload any)
}

type HookDeps struct {
	Roots      RootDeps
	Hosts      HostGate
	Sink       ports.EventSink
	Messages   MessageEvents
	Queue      QueueFlusher
	KeepWarm   WarmCompacts
	Loss       ContextLoss
	Nudges     ResumeNudges
	Reconcile  DeferredPasses
	Progress   ProgressArmer
	Claims     ClaimChecker
	Owed       OwedSettler
	Tools      HostToolsTable
	Quotas     QuotaWriter
	QuotaIDs   quota.Identities
	Limits     LimitClearer
	Agy        AgyWindow
	Notices    CodexNoticeScheduler
	Permission PermissionObserver
	Asks       AskAnswers
	LimitHits  LimitHitMarker
	APIErrors  APIErrorNudger
	Statusline StatuslineModels
	Background BackgroundHook
}

type hookHost struct{ d HookDeps }

func NewHookHost(d HookDeps) hookproc.Host { return hookHost{d: d} }

func (h hookHost) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return h.d.Roots.LocalTranscriptAllowed(ctx, bot, path)
}

func (h hookHost) LastWarmCompactAt(ctx context.Context, bot ports.BotID) (*time.Time, error) {
	return h.d.KeepWarm.LastWarmCompactAt(ctx, bot)
}

func (h hookHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.d.Messages.EmitMessageAdded(ctx, bot, m)
}

func (h hookHost) EmitTurn(ctx context.Context, turn ports.TurnID) { h.d.Messages.EmitTurn(ctx, turn) }

func (h hookHost) ScheduleFlushQueued(bot ports.BotID) { h.d.Queue.ScheduleFlushQueued(bot) }

func (h hookHost) EmitBotStatus(ctx context.Context, bot ports.BotID) {
	warnOn("hook: bot_status", h.d.Sink.BotStatusChanged(ctx, bot), "bot", bot)
}

func (h hookHost) Emit(ctx context.Context, event string, data map[string]any) {
	raw, err := serdejson.MarshalSortedString(data)
	if err == nil {
		_, err = h.d.Sink.Emit(ctx, ports.EventEnvelope{Kind: event, PayloadJSON: raw})
	}
	warnOn("hook: event not emitted", err, "event", event)
}

func (h hookHost) ObservePermissionNotification(ctx context.Context, run db.Run, at time.Time) error {
	return h.d.Permission.ObservePermissionNotification(ctx, run, at)
}

func (h hookHost) AfterTurnEnd(ctx context.Context, body hookrecv.HookBody, run *string, turn string) error {
	return h.d.Asks.AfterTurnEnd(ctx, body, run, turn)
}

func (h hookHost) CheckClaimCollision(ctx context.Context, ask hookproc.ClaimAsk) error {
	return h.d.Claims.CheckClaimCollision(ctx, ask)
}

func (h hookHost) TranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return h.d.Roots.TranscriptAllowed(ctx, bot, path)
}

func (h hookHost) AdmittedHostFence(ctx context.Context, bot db.Bot) *ports.HostFence {
	return admittedFence(ctx, h.d.Roots, h.d.Hosts, bot)
}

func admittedFence(ctx context.Context, roots RootDeps, hosts HostGate, bot db.Bot) *ports.HostFence {
	host, err := roots.botHost(ctx, bot.ID)
	if err != nil {
		return nil
	}
	fence, err := hosts.Fence(ctx, host)
	if err != nil {
		return nil
	}
	return fence
}

func AdmittedEpoch(ctx context.Context, roots RootDeps, hosts HostGate, bot db.Bot) (int64, bool) {
	fence := admittedFence(ctx, roots, hosts, bot)
	if fence == nil {
		return 0, false
	}
	return TargetEpoch(hosts, *fence)
}

func (h hookHost) TargetEpoch(_ context.Context, fence ports.HostFence) (int64, bool) {
	return TargetEpoch(h.d.Hosts, fence)
}

func (h hookHost) MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return h.d.LimitHits.MarkClaudeLimitHit(ctx, bot, line)
}

func (h hookHost) MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return h.d.LimitHits.MarkAgyLimitHit(ctx, bot, line)
}

func (h hookHost) MarkMuseLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return h.d.LimitHits.MarkMuseLimitHit(ctx, bot, line)
}

func (h hookHost) SettleOwedDeliveries(ctx context.Context, bot ports.BotID) error {
	return h.d.Owed.SettleOwedDeliveries(ctx, bot)
}

func (h hookHost) ContextLost(ctx context.Context, bot db.Bot, reason string, expected *string) error {
	return h.d.Loss.ContextLost(ctx, bot, reason, expected)
}

func (h hookHost) RetireContextLost(ctx context.Context, bot ports.BotID, session string) {
	h.d.Loss.RetireContextLost(ctx, bot, session)
}

func (h hookHost) PokeResumeNudge(bot ports.BotID) { h.d.Nudges.Poke(bot) }

func (h hookHost) AfterAPIStopFailure(bot ports.BotID, run ports.RunID) {
	h.d.APIErrors.AfterAPIStopFailure(bot, run)
}

func (h hookHost) ScheduleDeferredPass(host string) { h.d.Reconcile.ScheduleDeferredPass(host) }

func (h hookHost) AdoptStatuslineModel(ctx context.Context, run db.Run, payload any) {
	h.d.Statusline.AdoptStatuslineModel(ctx, run, payload)
}

func (h hookHost) HostTools(ctx context.Context) map[string]tools.HostTools {
	return h.d.Tools.HostTools(ctx)
}

func (h hookHost) IdentityForRun(bot db.Bot, run *db.Run) *string {
	return runquota.IdentityForRun(bot, run)
}

func (h hookHost) ResolveQuotaBase(_ context.Context, host, kind string, identity *string) (string, error) {
	return quota.ResolveQuotaBase(h.d.QuotaIDs, host, kind, identity)
}

func (h hookHost) SetQuota(_ context.Context, host, key string, q quota.Quota) {
	h.d.Quotas.Set(host, key, q)
}

func (h hookHost) AgyContextWindow(ctx context.Context) uint64 { return h.d.Agy.AgyContextWindow(ctx) }

func (h hookHost) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.d.Hosts.RunIfCurrent(ctx, fence, fn)
}

func (h hookHost) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.d.Progress.ArmProgress(ctx, run, bot, turn)
}

func (h hookHost) BackgroundStop(ctx context.Context, run db.Run, payload any) {
	h.d.Background.BackgroundStop(ctx, run, payload)
}

func (h hookHost) ScheduleCodexNoticeCapture(bot ports.BotID, run ports.RunID) {
	h.d.Notices.ScheduleCodexNoticeCapture(bot, run)
}

func (h hookHost) ClearLimitHitOlderThan(ctx context.Context, bot db.Bot, successAt time.Time) {
	_, err := h.d.Limits.ClearLimitHitForBotIfOlderThan(ctx, bot, successAt)
	warnOn("hook: limit hit kept", err, "bot", bot.ID)
}

func (h hookHost) LocalCodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	return h.d.Roots.LocalCodexHome(ctx, bot)
}
