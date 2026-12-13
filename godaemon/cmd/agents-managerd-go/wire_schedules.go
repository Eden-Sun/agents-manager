package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type schedulesWiring struct {
	live  *schedulesLive
	peers schedulesPeers
}

type schedulesLive struct {
	runner *schedules.Runner
	host   *schedules.LiveHost
}

type schedulesPeers struct {
	Push        func() (*webpush.Service, ports.Mode)
	ClaudeAPI   func() *claudeapi.API
	AgySessions schedules.AgySessions
}

var schedulesGaps = map[string]string{
	"Push":    "misc 領域：webpush.Service 還沒進 core；建好後指派 c.schedules.peers.Push，一併回它的 HTTP 出口的 PortMode",
	"Model":   "misc 領域：claudeapi.API（Settings、Keys、Ledger、Spend、Clock）還沒進 core；建好後指派 c.schedules.peers.ClaudeAPI。replay 固定用 schedules.Unclassified，不需要它",
	"Turns":   "life 領域 #2529：messages.Service 還沒指派到 c.lcRun.peers.Messages",
	"Queue":   "life 領域 #2519：sendwire.Ext（c.lcSend.peers）沒接齊，排隊的提示送不出去",
	"Starter": "life 領域 #2490：start／stop 的 peers（schedulesStartPeers）、hostauth 或 Launcher 沒接齊，bot 起不來",
}

var schedulesStartPeers = []string{
	"Messages", "Queue", "Prompt", "Prompts", "Nudger", "WatchPane", "StartHerdr", "StartForkSources", "StartNamingPolicy", "StartIdentities", "StartLauncher",
	"StartFlags", "StartTranscripts", "StartEffects", "StartAPIBots", "StartChildOps", "StartChildSafety", "StartSends", "StartPreflight",
	"AgyBusy", "Idle", "RecordDelivery", "CancelAPIErrorNudge", "StopPreview", "Reconcile", "MarkRunExited", "TranscriptRoots", "RestoreAgyEcho", "CodexHistory", "StopAPIBots",
}

func init() {
	allowedNil["schedules.live"] = "來源沒接齊（見 schedulesGaps）時群組留在 Rust、不建 runner（只限非 live；live 缺接線直接拒絕啟動）；接齊後 wireSchedules 一定會建，TestSchedulesOpensOnlyWithALiveHostAndRegistersThePoller 守這條"
}

type schedulesSources struct {
	Maintenance ports.MaintenancePort
	Model       schedcore.Model
	Push        schedules.Pusher
	Queue       schedules.QueueOps
	Turns       schedules.TurnEmitter
	Prompts     schedules.PromptPublisher
	Starter     schedules.Starter
	Base        schedules.BaseDispatcher
}

var schedulesFrom = func(c *core) schedulesSources {
	peers := c.schedules.peers
	src := schedulesSources{Maintenance: c.rt.Maintenance, Base: scheduleBase(c, peers.AgySessions), Model: c.scheduleClassifier()}
	if peers.Push != nil {
		if svc, mode := peers.Push(); svc != nil {
			src.Push = schedulePush{svc: svc, mode: mode}
		}
	}
	if w := c.lcSend.send; w != nil {
		src.Queue = scheduleQueue{Service: w.Queue, c: c}
		src.Prompts = schedulePrompts{Prompts: w.Prompts, c: c}
	}
	if c.lcRun.start != nil {
		src.Starter = scheduleStarter{Service: c.lcRun.start, c: c}
	}
	if p := c.lcRun.peers; p != nil && p.Messages != nil {
		if svc := p.Messages(); svc != nil {
			src.Turns = svc
		}
	}
	return src
}

func scheduleBase(c *core, sessions schedules.AgySessions) schedules.BaseDispatcher {
	if c.lcRun.start == nil || c.lcSend.send == nil || sessions == nil {
		return &schedules.BaseNotPorted{}
	}
	copies, err := agycopy.New(agycopy.Deps{
		Store: c.store, Exec: c.rt.HostExec, Hosts: scheduleAgyHosts{c.hosts.authority}, Identities: scheduleAgyIdentities{c.hosts.identities},
	})
	if err != nil {
		slog.Warn("schedules base-snapshot 沒接上", "error", err)
		return &schedules.BaseNotPorted{}
	}
	return schedules.NewBaseService(c.store, c.lcRun.start, schedules.AgyBase{Copies: copies, Prompts: c.lcSend.send.Orchestrator, Sessions: sessions})
}

type schedulesReadiness interface{ ready() error }

func schedulesUnready(d schedules.LiveDeps) []string {
	var out []string
	for _, name := range d.Missing() {
		out = append(out, strings.TrimSuffix(name+"："+schedulesGaps[name], "："))
	}
	if _, ok := d.Base.(*schedules.BaseNotPorted); ok {
		out = append(out, "Base：start／send 還沒建好，或 agycopy 建不起來")
	}
	for _, f := range []struct {
		name string
		v    any
	}{{"Queue", d.Queue}, {"Starter", d.Starter}} {
		if r, ok := f.v.(schedulesReadiness); ok {
			if err := r.ready(); err != nil {
				out = append(out, f.name+"："+schedulesGaps[f.name]+"（"+err.Error()+"）")
			}
		}
	}
	return out
}

func wireSchedules(c *core) error {
	c.schedules.live = nil
	apischedules.Reset()
	c.wireScheduleClassifier()
	src := schedulesFrom(c)
	d := schedules.LiveDeps{
		Locks:       c.rt.BotLock,
		Maintenance: src.Maintenance,
		Model:       src.Model,
		Events:      c.bus,
		Push:        src.Push,
		Queue:       src.Queue,
		Turns:       src.Turns,
		Prompts:     src.Prompts,
		Starter:     src.Starter,
		Base:        src.Base,
		Background:  c.state.Background,
		Life:        c.lifetime(),
	}
	if missing := schedulesUnready(d); len(missing) > 0 {
		if err := liveRequires(c, "schedules", missing); err != nil {
			return err
		}
		slog.Info("schedules 群組維持轉 Rust：正式 host 還沒接齊", "missing", missing)
		return nil
	}
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		return err
	}
	if problem := schedulesModeProblem(c.rt.Mode, src); problem != "" {
		if err := liveRequires(c, "schedules", problem); err != nil {
			return err
		}
		slog.Warn("schedules 群組維持轉 Rust：來源的模式與 RuntimeSet 不一致", "reason", problem)
		return nil
	}
	base, _ := src.Base.(*schedules.BaseService)
	if base != nil {
		if missing := base.Missing(); len(missing) > 0 {
			if err := liveRequires(c, "schedules base-snapshot", missing); err != nil {
				return err
			}
			slog.Info("schedules 群組維持轉 Rust：base-snapshot 缺依賴", "missing", missing)
			return nil
		}
	}
	runner := schedules.NewRunner(c.store, host)
	apischedules.ConfigureWithBase(c.store, runner, host, base)
	if deps.P2GroupEnabled("schedules") {
		c.loops = append(c.loops, loop{name: "schedules-poller", restartable: true, run: runner.Poll})
		if base != nil {
			c.loops = append(c.loops, loop{name: "agy-copy-sweep", restartable: true, run: base.SweepLoop})
		}
	}
	c.schedules.live = &schedulesLive{runner: runner, host: host}
	return nil
}

func schedulesModeProblem(mode ports.Mode, src schedulesSources) string {
	for _, f := range []struct {
		name   string
		v      any
		marked bool
	}{
		{"Starter", src.Starter, true}, {"Queue", src.Queue, true}, {"Prompts", src.Prompts, true},
		{"Push", src.Push, true}, {"Turns", src.Turns, false}, {"Maintenance", src.Maintenance, false},
		{"Model", src.Model, false}, {"Base", src.Base, false},
	} {
		m, ok := f.v.(ports.ModeMarker)
		switch {
		case ok && m.PortMode() != mode:
			return f.name + " 的 PortMode 是 " + string(m.PortMode()) + "，RuntimeSet 是 " + string(mode)
		case !ok && f.marked && mode != ports.ModeLive:
			return f.name + " 沒有標 PortMode，非 live 模式不接（會對真 pane 重啟、送鍵或對使用者送推播）"
		}
	}
	return ""
}

type scheduleQueue struct {
	*queue.Service
	c *core
}

func (q scheduleQueue) PortMode() ports.Mode { return q.c.rt.HerdrPort.PortMode() }

func (q scheduleQueue) ready() error {
	if missing := q.c.lcSend.send.Missing(); len(missing) > 0 {
		return errors.New("缺 " + strings.Join(missing, "、"))
	}
	return nil
}

type schedulePrompts struct {
	*prompt.Prompts
	c *core
}

func (p schedulePrompts) PortMode() ports.Mode { return p.c.rt.HerdrPort.PortMode() }

type scheduleStarter struct {
	*start.Service
	c *core
}

func (s scheduleStarter) PortMode() ports.Mode { return s.c.rt.HerdrPort.PortMode() }

func (s scheduleStarter) ready() error {
	return firstErr(s.c.apiRunAuthGate, func() error { return s.c.apiRunGate(schedulesStartPeers...) }, s.c.apiLauncherGate)
}

type scheduleAgyHosts struct{ hostwire.Authority }

func (h scheduleAgyHosts) Connected(_ context.Context, fence ports.HostFence) bool {
	return h.ConnectedAt(fence)
}

func (h scheduleAgyHosts) RemotePath(_ context.Context, fence ports.HostFence) string {
	entry, _ := h.Resolve(fence.HostID)
	return entry.Cfg.RemotePath
}

type scheduleAgyIdentities struct{ hostwire.Identities }

func (i scheduleAgyIdentities) ForHost(ctx context.Context, host, name string) *ports.IdentityInfo {
	info, err := i.IdentityForHost(ctx, host, name)
	if err != nil {
		slog.Warn("agy copies: identity unreadable", "host", host, "error", err)
		return nil
	}
	return info
}

func (scheduleAgyIdentities) LocalHome() string { return apiLocalHome() }

type schedulePush struct {
	svc  *webpush.Service
	mode ports.Mode
}

func (p schedulePush) PortMode() ports.Mode { return p.mode }

func (p schedulePush) SchedulePush(ctx context.Context, t schedules.Transition) {
	p.svc.SpawnSchedulePush(ctx, scheduleTransition(t))
}

func (p schedulePush) ScheduleBotUnavailablePush(ctx context.Context, code, name, reason, projectID, scheduleID, occurrenceID string) {
	p.svc.SpawnScheduleBotUnavailablePush(ctx, code, name, reason, projectID, scheduleID, occurrenceID)
}

func scheduleTransition(t schedules.Transition) webpush.ScheduleTransition {
	return webpush.ScheduleTransition{
		ScheduleCode: t.ScheduleCode,
		ScheduleName: t.ScheduleName,
		Outcome:      t.Outcome,
		Status:       t.Status,
		ProjectID:    t.ProjectID,
		ScheduleID:   t.ScheduleID,
		OccurrenceID: t.OccurrenceID,
	}
}
