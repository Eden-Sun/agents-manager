package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/apierrnudge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority/lpops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type lifecycleErrWiring struct {
	marks  *turnerror.Marker
	nudges *apierrnudge.Service
	hits   turnErrHits
}

var (
	_ observewire.LimitHitMarker = (*turnerror.Marker)(nil)
	_ observewire.APIErrorNudger = (*apierrnudge.Service)(nil)
	_ rq.OwedLimits              = (*turnerror.Marker)(nil)
)

func wireLifecycleTurnErr(c *core) error {
	marks := turnerror.NewMarker(turnerror.MarkerDeps{DB: c.store, Clock: c.rt.Clock, Quotas: c.run.quota, Host: turnErrLimits{c}, OnPhone: c.holds.OnPhone})
	nudges := apierrnudge.Wire{
		DB: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Lifetime: c.lifetime(),
		CaptureHost: turnErrHost{c: c, marks: marks},
		HoldOf:      c.lcRun.stop.HoldOf,
		QueueNudge:  c.lcSend.send.Orchestrator.QueueNudge,
		FlushQueue:  c.lcSend.send.Queue.ScheduleFlushQueued,
		Go: func(fn func()) {
			c.rt.BgTasks.Go(c.lifetime(), "api-error-nudge", func(context.Context) { fn() })
		},
	}.Service()
	c.lcErr = lifecycleErrWiring{marks: marks, nudges: nudges, hits: turnErrHits{c: c, owed: marks}}
	c.lcRun.peers.CancelAPIErrorNudge = nudges.CancelAPIErrorNudge
	c.lcRun.peers.TurnErrorKind = func(line string) *string {
		kind := classify.KindOf(line)
		return &kind
	}
	if c.run.quotaStore != nil {
		q := &c.lcSend.peers.Quota
		q.TryLimitHitForBot = c.lcErr.hits.TryLimitHitForBot
		q.RunningModel = func(ctx context.Context, bot db.Bot) *string { return rq.RunningModel(ctx, c.store, bot) }
	}
	return nil
}

type turnErrHost struct {
	c     *core
	marks *turnerror.Marker
}

var _ turnerror.CaptureHost = turnErrHost{}

func (h turnErrHost) messages() observewire.MessageEvents {
	if get := h.c.lcRun.peers.Messages; get != nil {
		if m := get(); m != nil {
			return m
		}
	}
	p := h.c.lcObs.peers
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.messages
}

func (h turnErrHost) ReadRunPaneRecentUnwrapped(ctx context.Context, run db.Run, pane string, lines int) (string, bool, error) {
	switch {
	case h.messages() == nil:
		return "", false, unwiredTurn("turn error capture: messages service")
	case h.c.rt.TurnEvents == nil || h.c.events.in.TurnChanged == nil:
		return "", false, unwiredTurn("turn error capture: turn projection")
	}
	text, err := rtSlots{h.c}.ReadRunPane(ctx, ports.BotID(run.BotID), run.HerdrSession, pane, ports.PaneReadRecentUnwrapped, uint32(max(lines, 0)))
	if err != nil || text == nil {
		return "", false, err
	}
	return *text, true, nil
}

func (h turnErrHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return poller.TurnEchoTexts(ctx, h.c.store, turn)
}

func (h turnErrHost) CodexPartialReply(screen string, sent []string) (string, bool) {
	return poller.CodexPartialReply(h.c.rt.CaptureParser, screen, sent)
}

func (h turnErrHost) MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return h.marks.MarkClaudeLimitHit(ctx, bot, line)
}

func (h turnErrHost) MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error {
	return h.marks.MarkAgyLimitHit(ctx, bot, line)
}

func (h turnErrHost) ClearAgyBusyForFailedTurn(ctx context.Context, turn ports.TurnID) error {
	return h.c.lcObs.hooks.resolve().agyBusy.ClearForFailedTurn(ctx, turn)
}

func (h turnErrHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	if events := h.messages(); events != nil {
		events.EmitMessageAdded(ctx, bot, m)
	}
}

func (h turnErrHost) TurnChanged(ctx context.Context, turn ports.TurnID) error {
	return rtSlots{h.c}.TurnChanged(ctx, turn)
}

func (h turnErrHost) EmitBotStatus(ctx context.Context, bot ports.BotID) {
	botStatusEmitter{h.c}.EmitBotStatus(ctx, string(bot))
}

type turnErrLimits struct{ c *core }

var _ turnerror.LimitHost = turnErrLimits{}

func (l turnErrLimits) NoFiveHour(key ports.QuotaKey) bool {
	return l.c.run.quotaStore != nil && l.c.run.quotaStore.NoFiveHour(key)
}

func (l turnErrLimits) StampQueued(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error {
	return l.c.lcSend.send.Queue.StampQueued(ctx, bot, identity, hit)
}

func (l turnErrLimits) NextResetForBot(ctx context.Context, bot db.Bot) *string {
	quotas, ids := l.c.run.quotaStore, l.c.run.peers.quotaIDs
	if quotas == nil || ids == nil {
		return nil
	}
	var reset *string
	if err := l.c.store.Read(func(q db.CoreConn) (err error) {
		reset, err = rq.NextResetForBot(ctx, q, quotas, ids, bot, l.c.rt.Clock.Now())
		return err
	}); err != nil {
		slog.Warn("cannot read the host or the run of a bot; no quota reset time from its readings", "bot", bot.ID, "error", err)
		return nil
	}
	return reset
}

func (l turnErrLimits) HostUTCOffsetSecs(host ports.HostID) (int32, bool) {
	seen, ok := l.c.hosts.tools.Snapshot(string(host))
	if !ok || seen.UTCOffsetSecs == nil {
		return 0, false
	}
	return int32(*seen.UTCOffsetSecs), true
}

type recordedHit quota.LimitHit

func (h recordedHit) TryLimitHitForBot(context.Context, db.Bot) (*quota.LimitHit, error) {
	hit := quota.LimitHit(h)
	return &hit, nil
}

func (l turnErrLimits) autoLowPriority(bot db.Bot) bool {
	cfg, err := l.c.hosts.cfg.Get()
	if err != nil {
		return false
	}
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.ID != nil && *b.ID == bot.ID {
				return lowpriority.AutoEnabled(b.AutoLowPriority, bot.Role)
			}
		}
	}
	return lowpriority.AutoEnabled(nil, bot.Role)
}

func (l turnErrLimits) ClaudeLimitRecorded(_ context.Context, bot db.Bot, hit quota.LimitHit) {
	if !lowpriority.ShouldAutoSend(l.autoLowPriority(bot), lowpriority.StateOf(bot.ID), db.Now(), hit.Bucket) {
		return
	}
	l.c.rt.BgTasks.Go(l.c.lifetime(), "auto-low-priority", func(ctx context.Context) {
		ops, err := lpops.New(lpops.Deps{
			Store: l.c.store, Limits: recordedHit(hit), Sender: l.c.lcSend.send.Slash, Runs: apiPromptRuns(l),
			Clock: l.c.rt.Clock, Spawn: l.c.rt.BgTasks,
		})
		if err == nil {
			_, _, err = ops.Press(ctx, bot)
		}
		if err != nil {
			slog.Warn("auto low-priority did not go out; the next new limit hit tries again", "bot", bot.ID, "error", err)
		}
	})
}

type turnErrHits struct {
	c    *core
	owed rq.OwedLimits
}

func (h turnErrHits) deps() (rq.HoldDeps, error) {
	store, ids := h.c.run.quotaStore, h.c.run.peers.quotaIDs
	if store == nil || ids == nil {
		return rq.HoldDeps{}, runnersUnwired("the quota store")
	}
	return rq.HoldDeps{
		DB: h.c.store, Quotas: store, Owed: h.owed, Ids: ids, Now: h.c.rt.Clock.Now,
		Identities: func(ctx context.Context, host string) []quota.IdentityCfg {
			list, err := h.c.lcRun.launcher.Identities(ctx, host)
			if err != nil {
				slog.Warn("identities unreadable", "host", host, "error", err)
			}
			out := make([]quota.IdentityCfg, len(list))
			for i, id := range list {
				out[i] = quota.IdentityCfg{Name: id.Name, Kind: id.Kind, Env: id.Env}
			}
			return out
		},
	}, nil
}

func (h turnErrHits) TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error) {
	d, err := h.deps()
	if err != nil {
		return nil, err
	}
	return rq.TryLimitHitForBot(ctx, d, bot)
}

func (h turnErrHits) LimitHitsForBots(ctx context.Context, bots []db.Bot) ([]*quota.LimitHit, error) {
	d, err := h.deps()
	if err != nil {
		return nil, err
	}
	return rq.LimitHitsForBots(ctx, d, bots), nil
}
