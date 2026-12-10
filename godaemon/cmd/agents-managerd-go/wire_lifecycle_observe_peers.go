package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/apierrornudge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/askanswers"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/backgroundhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/childruntime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/statuslinemodel"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type obsResolved struct {
	hosts      observewire.HostGate
	sessions   observewire.Sessions
	hostHomes  observewire.HostHomes
	tools      observewire.HostToolsTable
	queue      observewire.QueueFlusher
	keepWarm   observewire.WarmCompacts
	loss       observewire.ContextLoss
	nudges     observewire.ResumeNudges
	reconcile  observewire.DeferredPasses
	claims     observewire.ClaimChecker
	owed       observewire.OwedSettler
	limits     observewire.LimitClearer
	notices    observewire.CodexNoticeScheduler
	background observewire.BackgroundJobs
	blocked    observewire.BlockedReasons
	alerts     observewire.ChildAlerts
	interrupts hookproc.Interrupts
	quotaIDs   quota.Identities
	quotas     *quota.Store
	agyBusy    *agybusy.Tracker
	relays     *agentrelay.Store
	cacheClock *cacheclock.Clock
	missing    map[string]string
}

var obsFallbackNotes = map[string]string{
	"hosts":         "W6 #2525：core 沒有 hostauth.Manager，主機一律視為未連線",
	"sessions":      "W6 #2525：core 沒有 hostwire.Sessions，pane 一律找不到 session",
	"identities":    "W6 #2525：沒有 identities（ForHost／LocalHome）的實作，身份 home 一律未知",
	"hostHomes":     "W6 #2525：core 沒有 hostauth.Manager.Home",
	"tools":         "W6 #2525：tools.Cache 沒有匯出整張表（HostTools／utc_offset_secs），暫回空表",
	"queue":         "W1B #2519：c.lcSend.send.Queue 不在",
	"nudges":        "W1B #2519：c.lcSend.send.Nudger 不在",
	"owed":          "W1B #2519：c.lcSend.send.Owed 不在",
	"keepWarm":      "W1E #2530：c.lcTurn.keepWarm 不在",
	"cacheClock":    "W1E #2530：c.lcTurn.ledger 不在",
	"loss":          "W1A #2518：c.lcRun.start 不在",
	"interrupts":    "W1A #2518：c.lcRun.stop 不在",
	"background":    "W1A #2518：c.lcRun.counts 不在",
	"alerts":        "W1A #2518：c.lcRun.alerts 不在",
	"reconcile":     "W2 #2521：reconcile.Runner.ScheduleDeferredPass 未進 core，暫不排延後 pass",
	"claims":        "W1D #2529：judge.CollisionSpawner 缺 CheckClaimCollision 介面，暫不查撞單",
	"notices":       "W1B #2519：delivery.CodexNotices 缺 ScheduleCodexNoticeCapture 介面，暫不排擷取",
	"blocked":       "W1A #2518：pending_question 的 blocked reason 表未移植，暫視為沒有",
	"quotaIDs":      "W2 #2521：quota.Identities 未進 core，身份一律未知",
	"quotas":        "W2 #2521：quota.Store 單一實例未進 core，暫用 observe 自建的一顆（只寫 shadow DB）",
	"agyBusy":       "W1D #2539：agybusy.Tracker 單一實例未進 core，暫用 observe 自建的一顆（送達端看不到）",
	"relays":        "W1B #2519：agentrelay.Store 單一實例未進 core，暫用 observe 自建的一顆（送達端看不到）",
	"noFiveHour":    "#2551：no_five_hour 判斷未進 core，一律視為有 5 小時窗",
	"limitRecorded": "#2539：low_priority::on_claude_limit_hit 未移植，撞限後不通知 low_priority",
	"rt.EventSink":  "W8 #2526",
	"rt.TurnClose":  "W1E #2530",
	"rt.PaneProbe":  "W6 #2525",
	"lcPoll":        "W1D #2529（messages.Service、poller.Service）",
}

func (w *lifecycleObserveWiring) Missing() []string {
	r := w.hooks.resolve()
	out := make([]string, 0, len(r.missing))
	for name := range r.missing {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (h *obsHooks) resolve() obsResolved {
	c, p := h.c, h.c.lcObs.peers
	p.mu.RLock()
	r := obsResolved{
		hosts: p.hosts, sessions: p.sessions, hostHomes: p.hostHomes, tools: p.tools, queue: p.queue,
		keepWarm: p.keepWarm, loss: p.loss, nudges: p.nudges, reconcile: p.reconcile, claims: p.claims,
		owed: p.owed, limits: p.limits, notices: p.notices, background: p.background, blocked: p.blocked,
		alerts: p.alerts, interrupts: p.interrupts, quotaIDs: p.quotaIDs, quotas: p.quotas,
		agyBusy: p.agyBusy, relays: p.relays, cacheClock: p.cacheClock, missing: map[string]string{},
	}
	identities := p.identities
	p.mu.RUnlock()
	gap := func(name string) { r.missing[name] = obsFallbackNotes[name] }
	if auth := c.hosts.auth; auth != nil {
		if r.hosts == nil {
			r.hosts = auth
		}
		if r.hostHomes == nil {
			r.hostHomes = auth
		}
	}
	if s := c.hosts.sessions; r.sessions == nil && s != nil {
		r.sessions = obsSessions{s}
	}
	if send := c.lcSend.send; send != nil {
		if r.queue == nil && send.Queue != nil {
			r.queue = send.Queue
		}
		if r.nudges == nil && send.Nudger != nil {
			r.nudges = send.Nudger
		}
		if r.owed == nil && send.Owed != nil {
			r.owed = send.Owed
		}
	}
	if r.keepWarm == nil && c.lcTurn.keepWarm != nil {
		r.keepWarm = c.lcTurn.keepWarm
	}
	if r.cacheClock == nil {
		r.cacheClock = c.lcTurn.ledger
	}
	if r.loss == nil && c.lcRun.start != nil {
		r.loss = c.lcRun.start
	}
	if r.interrupts == nil && c.lcRun.stop != nil {
		r.interrupts = c.lcRun.stop
	}
	if r.background == nil && c.lcRun.counts != nil {
		r.background = c.lcRun.counts
	}
	if r.alerts == nil && c.lcRun.alerts != nil {
		r.alerts = c.lcRun.alerts
	}
	h.fallbackMu.Lock()
	defer h.fallbackMu.Unlock()
	if r.hosts == nil {
		gap("hosts")
		r.hosts = obsNoHosts{}
	}
	if r.hostHomes == nil {
		gap("hostHomes")
		r.hostHomes = obsNoHosts{}
	}
	if r.sessions == nil {
		gap("sessions")
		r.sessions = obsNoSessions{}
	}
	if identities == nil {
		gap("identities")
	}
	if r.tools == nil {
		gap("tools")
		r.tools = obsNoTools{}
	}
	for name, open := range map[string]bool{
		"queue": r.queue == nil, "nudges": r.nudges == nil, "owed": r.owed == nil, "keepWarm": r.keepWarm == nil,
		"cacheClock": r.cacheClock == nil, "loss": r.loss == nil, "interrupts": r.interrupts == nil,
		"background": r.background == nil, "alerts": r.alerts == nil,
		"rt.EventSink": c.rt.EventSink == nil, "rt.TurnClose": c.rt.TurnClose == nil, "rt.PaneProbe": c.rt.PaneProbe == nil,
		"lcPoll": c.lcPoll.messages == nil || c.lcPoll.progress == nil,
	} {
		if open {
			gap(name)
		}
	}
	if r.reconcile == nil {
		gap("reconcile")
		r.reconcile = obsNoop{}
	}
	if r.claims == nil {
		gap("claims")
		r.claims = obsNoop{}
	}
	if r.notices == nil {
		gap("notices")
		r.notices = obsNoop{}
	}
	if r.blocked == nil {
		gap("blocked")
		r.blocked = obsNoop{}
	}
	if r.quotaIDs == nil {
		gap("quotaIDs")
		r.quotaIDs = obsNoop{}
	}
	if r.quotas == nil {
		gap("quotas")
		if h.fallbackQuotas == nil {
			h.fallbackQuotas = quota.NewStore(filepath.Join(c.shadowRoot, "observe-quota"), r.quotaIDs, obsNoop{}, quota.SQLCache{DB: c.conn},
				func(kind string, payload map[string]any) {
					warnObs("quota event", c.bus.Emit(context.Background(), kind, payload))
				})
		}
		r.quotas = h.fallbackQuotas
	}
	if r.limits == nil {
		var judge runquota.ClearedNoter = obsNoop{}
		if c.lcPoll.judge != nil {
			judge = c.lcPoll.judge
		}
		r.limits = obsLimits{d: runquota.ClearDeps{DB: c.store, Quotas: r.quotas, Push: obsNoop{}, Judge: judge, Ids: r.quotaIDs}}
	}
	if r.agyBusy == nil {
		gap("agyBusy")
		if h.fallbackBusy == nil {
			h.fallbackBusy = agybusy.New(c.store, c.rt.Clock, nil)
		}
		r.agyBusy = h.fallbackBusy
	}
	if r.relays == nil {
		gap("relays")
		if h.fallbackRelays == nil {
			h.fallbackRelays = agentrelay.New(c.rt.Clock)
		}
		r.relays = h.fallbackRelays
	}
	gap("noFiveHour")
	gap("limitRecorded")
	return r
}

func warnObs(what string, err error) {
	if err != nil {
		slog.Warn("lifecycle observe: "+what, "error", err)
	}
}

type obs2540 struct {
	permission observewire.PermissionObserver
	asks       *askanswers.Service
	limitHits  *turnerror.Service
	apiErrors  *apierrornudge.Service
	statusline *statuslinemodel.Service
	background *backgroundhook.Hook
	child      obsChild
}

func (h *obsHooks) build2540(r obsResolved, tracker *observed.Tracker) obs2540 {
	c := h.c
	roots := *c.lcObs.roots
	status := func(ctx context.Context, bot ports.BotID) {
		warnObs("bot_status", c.rt.EventSink.BotStatusChanged(ctx, bot))
	}
	emit := observewire.NewHookHost(observewire.HookDeps{Sink: c.rt.EventSink}).Emit
	snaps := backgroundhook.New(c.rt.Clock)
	if c.lcRun.peers != nil && c.lcRun.peers.HookDetails == nil {
		c.lcRun.peers.HookDetails = snaps.HookDetails
	}
	services := lcaux.ServicesDeps{Store: c.store, Herdr: c.rt.HerdrPort, HostRun: c.rt.HostRuntime, HostExec: c.rt.HostExec}
	access := &runwire.QuotaAccess{Mode: c.rt.Mode, Store: r.quotas, Ids: r.quotaIDs, Push: obsNoop{}, Cleared: obsNoop{},
		NoFiveHour: func(string) bool { return false }}
	errs := turnerror.New(turnerror.Deps{
		Store: c.store, Quota: access, Parser: c.rt.CaptureParser, Messages: c.lcPoll.messages, Now: c.rt.Clock.Now, Status: status,
		ReadPane: func(ctx context.Context, run db.Run, pane string, lines uint32) (string, bool, error) {
			if c.rt.RunPaneReader == nil {
				return "", false, errors.New("RunPaneReader 未接")
			}
			var session *ports.SessionID
			if run.HerdrSession != nil && *run.HerdrSession != "" {
				s := ports.SessionID(*run.HerdrSession)
				session = &s
			}
			out, err := c.rt.RunPaneReader.ReadRunPane(ctx, ports.BotID(run.BotID), session, pane, ports.PaneReadRecentUnwrapped, lines)
			if err != nil || out == nil {
				return "", false, err
			}
			return *out, true, nil
		},
		Echoes: func(ctx context.Context, turn ports.TurnID) ([]string, error) {
			return poller.TurnEchoTexts(ctx, c.store, turn)
		},
		BillingIdentity: func(ctx context.Context, bot db.Bot) (identity *string, err error) {
			err = c.store.Read(func(q db.CoreConn) error {
				identity, err = runquota.BillingIdentity(ctx, q, bot)
				return err
			})
			return identity, err
		},
		Stamp: func(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error {
			if c.lcSend.send == nil || c.lcSend.send.Queue == nil {
				return errors.New("queue.Service 未接，quota hold 沒蓋")
			}
			return c.lcSend.send.Queue.StampQueued(ctx, bot, identity, hit)
		},
		AgyBusyClear:        r.agyBusy.ClearForFailedTurn,
		NoFiveHour:          func(string) bool { return false },
		ClaudeLimitRecorded: func(context.Context, db.Bot, quota.LimitHit) {},
		HostUTCOffset:       func(context.Context, string) (int32, bool) { return 0, false },
		NextReset: func(ctx context.Context, bot db.Bot) (next *string) {
			err := c.store.Read(func(q db.CoreConn) (err error) {
				next, err = runquota.NextResetForBot(ctx, q, r.quotas, r.quotaIDs, bot, c.rt.Clock.Now())
				return err
			})
			warnObs("next reset", err)
			return next
		},
	})
	nudges := apierrornudge.New(apierrornudge.Deps{
		Store: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Capture: errs.Capture,
		HoldOf: func(bot ports.BotID) (time.Time, bool) {
			if c.lcRun.stop == nil {
				return time.Time{}, false
			}
			return c.lcRun.stop.HoldOf(bot)
		},
		QueueNudge: func(ctx context.Context, conv, bot, text, crid, from string) (string, error) {
			if c.lcSend.send == nil || c.lcSend.send.Prompts == nil {
				return "", errors.New("prompt.Prompts 未接")
			}
			out, err := c.lcSend.send.Prompts.QueueForNextTurn(ctx, conv, bot, text, text, crid, prompt.DaemonNoticeRelay(&from))
			return string(out.TurnID), err
		},
		Flush: r.queue.ScheduleFlushQueued,
	})
	return obs2540{
		permission: tracker,
		asks: askanswers.New(askanswers.Deps{
			Store: c.store, Sink: c.rt.EventSink, Clock: c.rt.Clock, FS: c.rt.LocalFS,
			LocalTranscriptAllowed: roots.LocalTranscriptAllowed,
			HostEpoch: func(ctx context.Context, bot db.Bot) (int64, bool) {
				var host string
				if err := c.store.Read(func(q db.CoreConn) (err error) {
					host, err = db.BotHost(ctx, q, bot.ID)
					return err
				}); err != nil {
					return 0, false
				}
				fence, err := r.hosts.Fence(ctx, ports.HostID(host))
				if err != nil || fence == nil {
					return 0, false
				}
				return observewire.TargetEpoch(r.hosts, *fence)
			},
		}),
		child:      obsChild{store: c.store, emit: emit},
		limitHits:  errs,
		apiErrors:  nudges,
		statusline: statuslinemodel.New(statuslinemodel.Deps{Store: c.store, EmitBotStatus: status, Emit: emit}),
		background: backgroundhook.NewHook(backgroundhook.Deps{
			Snapshots: snaps, Counts: c.lcRun.counts, Status: status, Tasks: c.rt.BgTasks,
			Services: func(ctx context.Context, run db.Run, pane string) uint32 {
				return lcaux.Services(ctx, services, run, pane)
			},
		}),
	}
}

type obsSessions struct {
	s interface{ SessionForHost(string) (string, bool) }
}

func (a obsSessions) SessionForHost(_ context.Context, host ports.HostID) (ports.SessionID, bool) {
	s, ok := a.s.SessionForHost(string(host))
	return ports.SessionID(s), ok
}

type obsLimits struct{ d runquota.ClearDeps }

func (l obsLimits) ClearLimitHitForBotIfOlderThan(ctx context.Context, bot db.Bot, at time.Time) (bool, error) {
	return runquota.ClearLimitHitForBotIfOlderThan(ctx, l.d, bot, at)
}

var errObsNoHost = errors.New("主機權威未接上（W6 #2525）")

type obsNoHosts struct{}

func (obsNoHosts) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return nil, errObsNoHost
}
func (obsNoHosts) RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error) {
	return false, nil
}
func (obsNoHosts) Resolve(ports.HostID) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{}, false
}
func (obsNoHosts) Home(context.Context, ports.HostFence) (string, error) { return "", errObsNoHost }

type obsNoSessions struct{}

func (obsNoSessions) SessionForHost(context.Context, ports.HostID) (ports.SessionID, bool) {
	return "", false
}

type obsNoTools struct{}

func (obsNoTools) HostTools(context.Context) map[string]tools.HostTools {
	return map[string]tools.HostTools{}
}

type obsNoop struct{}

func (obsNoop) ScheduleDeferredPass(string)                                  {}
func (obsNoop) CheckClaimCollision(context.Context, hookproc.ClaimAsk) error { return nil }
func (obsNoop) ScheduleCodexNoticeCapture(ports.BotID, ports.RunID)          {}
func (obsNoop) IsSet(ports.RunID) bool                                       { return false }
func (obsNoop) Forget(ports.RunID)                                           {}
func (obsNoop) IdentityForHost(string, string) (quota.IdentityCfg, bool) {
	return quota.IdentityCfg{}, false
}
func (obsNoop) HostToolsDetected(string) bool                                            { return false }
func (obsNoop) IsCurrent(*quota.Fence) bool                                              { return true }
func (obsNoop) SpawnQuotaPush(context.Context, string, string, *string, *string, string) {}
func (obsNoop) ClearQuota(string)                                                        {}
func (obsNoop) NoteCleared(context.Context, string) error                                { return nil }

type obsChild struct {
	store *db.CoreStore
	emit  childruntime.Emitter
}

func (o obsChild) Follow(ctx context.Context, bot ports.BotID, model, effort *string) error {
	return childruntime.Follow(ctx, o.store, o.emit, string(bot), model, effort)
}
