package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudesessionwatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/updatewatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ws"
)

const (
	wsGroup        = "ws"
	defaultSession = "default"
)

type eventsInputs struct {
	TurnChanged func(ctx context.Context, turn ports.TurnID) error

	Sessions        events.Sessions
	HookProcessor   events.HookProcessor
	StatusProcessor events.StatusProcessor
	Receipt         events.ClaudeReceipt
	DangerousRm     events.DangerousRmStatus
	DangerousBlock  events.DangerousRmBlocked
	Observers       events.StatusObservers
	Stall           events.StallCanceller
	Nudge           events.ResumeNudger
	Survey          events.SurveyDismisser
	CodexNotice     events.CodexNoticeCapture
	ChildAlerts     events.ChildAlerts
	CodexMigration  events.CodexMigration
	BlockedReasons  events.BlockedReasons
	CodexQuestions  events.CodexAsyncQuestions
	FalseBlocked    events.FalseBlockedSettler
	SessionPause    events.SessionPauser
	ExternalTurns   events.ExternalTurnBegin
	RemoteDrain     events.RemoteDrainer
	Fallback        events.FallbackTimers
	Prompt          events.PromptSuggestions
	Composer        events.ComposerDraftWatch
	Queue           events.QueueFlush
	Restart         events.UpdateRestarter
	Transcript      events.IdleTranscriptSync
	Exits           events.RunExiter
	Reconcile       events.HostReconciler
	RunSessions     events.RunSessions

	MainSession           func() string
	MainConnected         func(ctx context.Context, up bool)
	DefaultConnected      func(ctx context.Context, up bool)
	SyncDefault           func(ctx context.Context) error
	RefreshHerdrVersion   func(ctx context.Context, host string)
	ReconcileAndAutostart func(ctx context.Context, host string, autostart bool)
	WantsReconcile        func(ctx context.Context, host, session string, data map[string]any) bool
	RequestImmediatePass  func(host string)

	Hosts             func(ctx context.Context) []events.TitleHost
	HostFence         func(ctx context.Context, host string) (ports.HostFence, bool)
	PollTitles        func(ctx context.Context, host, session, fallback string)
	DefaultIsUp       func() bool
	ClaudeIdentities  func(ctx context.Context, host string) []string
	IdentityConfigDir func(ctx context.Context, host, identity string) (string, error)

	HostTools          func(host string) (tools.HostTools, bool)
	KindDisabled       func(ctx context.Context, host, kind string) bool
	HerdrServerVersion func(ctx context.Context, host string) (string, bool)
	CodexChangelog     func(ctx context.Context) (string, error)
	AgyLatest          func(ctx context.Context) (string, error)
	AutoUpdateKinds    func(ctx context.Context) []string
	ChangelogDetected  func(ctx context.Context, event map[string]any)
	CLIUpdate          func(ctx context.Context, host, kind, target string) (updateID string, err error)
	AgyInstall         func(ctx context.Context, host string) (string, error)

	ObserveRunScreen func(ctx context.Context, run db.Run, kind, screen string)
	RetainRunState   func(ctx context.Context, active []string)
	RetainBotState   func(ctx context.Context, live []string)
}

var pendingEventInputs = map[string]string{
	"TurnChanged":    "W1D #2529（messages.Service.TurnChanged）",
	"Sessions":       "W6 #2525（各主機 herdr client、連線狀態）",
	"DangerousRm":    "W1C #2520（dangerous_rm 狀態）",
	"DangerousBlock": "W1C #2520（dangerous_rm 擋下通知）",
	"Observers":      "W3 #2522（go/2480m idlesleep ObserveStatus）",
	"Stall":          "W1D #2529（poller 的 stall 計時）",
	"Nudge":          "W1B #2519（prompt 的 resume nudge）",
	"Survey":         "W1A #2518（tuiprompts 問卷）",
	"CodexNotice":    "W1B #2519（delivery.CodexNotices）",
	"CodexMigration": "W1A #2518（codex model migration）",
	"BlockedReasons": "W1A #2518（pending_question）",
	"CodexQuestions": "W1A #2518（codex_async_question）",
	"FalseBlocked":   "W1C #2520（誤判 blocked 的收斂）",
	"SessionPause":   "W2 #2521（sessionpaused）",
	"ExternalTurns":  "W1C #2520（外部起的回合）",
	"RemoteDrain":    "W1D #2529（spoolreplay.Replayer）",
	"Fallback":       "W1D #2529（poller 的 fallback 計時）",
	"Prompt":         "W1B #2519（prompt suggestion）",
	"Composer":       "W1B #2519（go/2470c composerdraft）",
	"Queue":          "W1B #2519（queue.Service 的 flush／deferred live）",
	"Restart":        "W6 #2525（update restart 排程）",
	"Transcript":     "W1C #2520（閒置時同步 transcript）",
	"Reconcile":      "W2 #2521（reconcile.Runner）",
	"RunSessions":    "W6 #2525（Rust App::session_for_run：run.herdr_session，空的退回 session_for_bot）",

	"MainSession":           "W6 #2525（[server].herdr_session）",
	"MainConnected":         "W6 #2525（app.connected＋emit_daemon_status）",
	"RefreshHerdrVersion":   "W6 #2525（refresh_herdr_version）",
	"ReconcileAndAutostart": "W2 #2521（messages.ReconcileAndAutostart 包 reconcile.Runner）",
	"WantsReconcile":        "W1D #2529（messages.DetectionWantsReconcile）",
	"RequestImmediatePass":  "W2 #2521（reconcile.Runner.RequestImmediatePass）",

	"Hosts":             "W6 #2525（hosts.list()：名稱、是否本機、是否連線）",
	"HostFence":         "W6 #2525（hosts.fence(host)）",
	"PollTitles":        "W1D #2529（herdr_for_session＋messages.Service.PollTitles）",
	"DefaultIsUp":       "W1A #2518（default_connected 旗標）",
	"ClaudeIdentities":  "W6 #2525（tools.IdentitiesForHost 取 kind=claude 的名稱）",
	"IdentityConfigDir": "W1A #2518（lifecycle::identity_config_dir；空字串＝預設身分）",

	"HostTools":          "W6 #2525（tools.Cache 的每台主機快照）",
	"KindDisabled":       "W1A #2518（identity_prefs::kind_disabled）",
	"HerdrServerVersion": "W6 #2525（連線中主機最後一次 pong 的版本）",
	"CodexChangelog":     "地基缺口：changelog::fetch_changelog（codex releases 快取）尚無 Go 實作",
	"AgyLatest":          "地基缺口：agy_install::latest_version 尚無 Go 實作",
	"AutoUpdateKinds":    "W6 #2525（cfg.updates_fresh().auto）",
	"ChangelogDetected":  "地基缺口：changelog_translate::kick_detected 尚無 Go 實作",
	"CLIUpdate":          "地基缺口：cli_update::start 尚無 Go 實作（衝突回 upstreamupdate.ErrInstallBusy）",
	"AgyInstall":         "地基缺口：agy_install::install 尚無 Go 實作（忙碌回 upstreamupdate.ErrInstallBusy）",

	"RetainBotState": "W1D #2529（依 live bot 清 per-bot 帳：pane_identity、bot_state、child_alerts、bot locks）",
}

type statusInputs struct {
	Counts     *lcaux.BackgroundCounts
	Overlay    lcaux.RunOverlayProvider
	CacheClock *cacheclock.Clock
	Flags      botstatus.SendNowFlags
	LimitHits  botstatus.LimitHits
}

var pendingStatusInputs = map[string]string{
	"Counts":     "W1A #2518（c.lcRun.counts；W1D #2529 的 poller 也寫這一顆，Rust 畫面輪詢記下的「已知為 0」才進得了 run.background_jobs）",
	"Overlay":    "W1A #2518（runwire.RunOverlay；CompactingSince 要讀 W1C #2520 observe 用的那一顆 compacting tracker，不另建）",
	"CacheClock": "W1E #2530（c.lcTurn.ledger）",
	"Flags":      "W6 #2525（設定的 codex.instant_interrupt／agy send-now steer）",
	"LimitHits":  "W2 #2521（quota 的 TryLimitHitForBot；與 queue.QuotaServices、hookproc.Processor 讀同一個撞限來源）",
}

type eventsWiring struct {
	in        eventsInputs
	recovery  recoveryInputs
	reconnect *reconnectRecovery
	status    statusInputs
	project   *botstatus.Projector
	sink      *eventbus.Sink
	turns     *eventbus.Turns
	registry  *events.Registry
	ws        *ws.Handler
	runtime   *eventsRuntime
}

type eventsRuntime struct {
	c           *core
	statusLines *events.StatusLines
	status      *events.StatusPath
	closer      *events.CloseHandler
	global      *events.Global
	worker      *events.Worker
	titles      *events.TitlePoller
	sessions    *claudesessionwatch.Watcher
	upstream    *upstreamupdate.Runner
	updates     *updatewatch.Watcher
}

func (c *core) hostIsCurrent(ctx context.Context, fence ports.HostFence) bool {
	cur, ok := c.events.in.HostFence(ctx, fence.HostID)
	return ok && cur.SameAuthority(fence)
}

func (c *core) readRunPane(ctx context.Context, run db.Run, lines int) (string, bool) {
	if c.rt.RunPaneReader == nil || run.PaneID == nil {
		return "", false
	}
	text, err := c.rt.RunPaneReader.ReadRunPane(ctx, run.BotID, run.HerdrSession, *run.PaneID, ports.PaneReadVisible, uint32(lines))
	if err != nil || text == nil {
		return "", false
	}
	return *text, true
}

func buildUpdateWatcher(c *core, upstream *upstreamupdate.Runner) (*updatewatch.Watcher, error) {
	in := c.events.in
	return updatewatch.New(updatewatch.Deps{
		Store: c.store,
		Disk: &updatewatch.DiskVersions{
			Fence:     in.HostFence,
			IsCurrent: c.hostIsCurrent,
			Probe:     c.installedVersion,
		},
		ReadPane: c.readRunPane,
		Observe:  in.ObserveRunScreen,
		RetainRuns: func(ctx context.Context, active []string) {
			codexupdate.RetainRuns(active)
			in.RetainRunState(ctx, active)
		},
		RetainBots: in.RetainBotState,
		BotHost: func(ctx context.Context, bot string) (string, error) {
			var host string
			err := c.store.Read(func(q db.CoreConn) error {
				var err error
				host, err = db.BotHost(ctx, q, bot)
				return err
			})
			return host, err
		},
		ClaudeTarget: func(host string) (string, bool) { return upstream.Watch.LatestTargetForHost("claude", host) },
		BotStatus:    botStatusEmitter{c}.EmitBotStatus,
		RunIfCurrent: c.hosts.auth.RunIfCurrent,
	})
}

func (c *core) hostExec(ctx context.Context, fence ports.HostFence, script string) (ports.ExecResult, error) {
	if fence.HostID == events.LocalHost {
		return c.rt.HostExec.Exec(ctx, fence, script, nil)
	}
	entry, ok := c.hosts.auth.Resolve(fence.HostID)
	if !ok {
		return ports.ExecResult{}, fmt.Errorf("找不到主機 %s", fence.HostID)
	}
	res, err := c.rt.HostExec.Exec(ctx, fence, hosts.RemotePathPrefix(entry.Cfg.RemotePath)+script, nil)
	if err != nil {
		return ports.ExecResult{}, err
	}
	if res.ExitCode != 0 {
		why := strings.TrimSpace(res.Stderr)
		if why == "" {
			why = "no stderr"
		}
		return ports.ExecResult{}, fmt.Errorf("ssh %s failed (exit status: %d): %s", entry.Cfg.SSH, res.ExitCode, why)
	}
	return res, nil
}

func (c *core) hostConnected(ctx context.Context, host string) bool {
	for _, h := range c.events.in.Hosts(ctx) {
		if h.Name == host {
			return h.Local || h.Connected
		}
	}
	return false
}

func (c *core) installedVersion(ctx context.Context, host, kind string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, upstreamupdate.VersionTimeout)
	defer cancel()
	fence, ok := c.events.in.HostFence(ctx, host)
	if !ok {
		return "", fmt.Errorf("unknown host `%s`", host)
	}
	if !c.hostConnected(ctx, host) {
		return "", fmt.Errorf("host `%s` 未連線，讀不到磁碟上的 `%s` 版本", host, kind)
	}
	res, err := c.hostExec(ctx, fence, upstreamupdate.InstalledVersionScript(kind))
	if err != nil {
		return "", err
	}
	return upstreamupdate.ParseInstalledVersion(kind, res.Stdout)
}

func (c *core) emitUpstream(ctx context.Context, kind string, payload map[string]any) {
	if err := c.bus.Emit(ctx, kind, payload); err != nil {
		slog.Warn("upstream_update not emitted", "error", err)
	}
}

type upstreamInstaller struct{ c *core }

func (u upstreamInstaller) shadow() bool { return u.c.rt.Mode != ports.ModeLive }

func (u upstreamInstaller) CLIUpdate(ctx context.Context, host, kind, target string) (string, error) {
	if u.shadow() {
		return "", u.c.deny.refuse("cli update")
	}
	return u.c.events.in.CLIUpdate(ctx, host, kind, target)
}

func (u upstreamInstaller) AgyInstall(ctx context.Context, host string) (string, error) {
	if u.shadow() {
		return "", u.c.deny.refuse("agy install")
	}
	return u.c.events.in.AgyInstall(ctx, host)
}

func (u upstreamInstaller) GrokUpdate(ctx context.Context, fence ports.HostFence) error {
	return upstreamupdate.GrokExec{Exec: u.c.hostExec}.Update(ctx, fence, fence.HostID == events.LocalHost)
}

func (u upstreamInstaller) DetectVersion(ctx context.Context, fence ports.HostFence, kind string) (string, bool) {
	got, err := tools.Detect(ctx, tools.Deps{
		Exec: u.c.rt.HostExec, Auth: u.c.hosts.auth, Cache: u.c.hosts.tools, Now: db.Now, Config: u.c.hosts.conns.peers.identities,
	}, fence.HostID, fence)
	if err != nil || got.Tools.Tools[kind].Version == nil {
		return "", false
	}
	return *got.Tools.Tools[kind].Version, true
}

func (c *core) hostNames(ctx context.Context) []string {
	hosts := c.events.in.Hosts(ctx)
	out := make([]string, len(hosts))
	for i, h := range hosts {
		out[i] = h.Name
	}
	return out
}

func buildUpstreamRunner(c *core) (*upstreamupdate.Runner, error) {
	in := c.events.in
	return upstreamupdate.NewRunner(&upstreamupdate.Runner{
		Watch: &upstreamupdate.Watch{},
		Emit:  c.emitUpstream,
		Live: upstreamupdate.Live{
			Store:              c.store,
			Fetch:              upstreamupdate.HTTPFetch{RT: c.deny, Delays: upstreamupdate.HTTPRetryDelays}.Get,
			CodexChangelog:     in.CodexChangelog,
			AgyLatest:          in.AgyLatest,
			HostNames:          c.hostNames,
			KindDisabled:       in.KindDisabled,
			Tools:              in.HostTools,
			InstalledVersion:   c.installedVersion,
			HerdrServerVersion: in.HerdrServerVersion,
		},
		Last:         upstreamupdate.FileLast{FS: c.rt.LocalFS, Path: upstreamupdate.LastPath(c.rt.RuntimeMeta.DataDir())},
		Attempts:     upstreamupdate.Attempts{FS: c.rt.LocalFS, Path: upstreamupdate.AttemptsPath(c.rt.RuntimeMeta.DataDir())},
		Installer:    upstreamInstaller{c},
		AutoKinds:    in.AutoUpdateKinds,
		KindDisabled: in.KindDisabled,
		KickDetected: in.ChangelogDetected,
		Fence:        in.HostFence,
		IsCurrent:    c.hostIsCurrent,
		Lifetime:     c.lifetime(),
		Shadow:       c.rt.Mode != ports.ModeLive,
	})
}

func (c *core) hostScript(ctx context.Context, host, script string) (string, error) {
	fence, ok := c.events.in.HostFence(ctx, host)
	if !ok {
		return "", fmt.Errorf("找不到主機 %s", host)
	}
	ctx, cancel := context.WithTimeout(ctx, claudesessionwatch.ExecTimeout)
	defer cancel()
	res, err := c.hostExec(ctx, fence, script)
	if err != nil {
		return "", err
	}
	if host != events.LocalHost {
		return res.Stdout, nil
	}
	return res.Stdout + res.Stderr, nil
}

func (c *core) sessionWatchHosts(ctx context.Context) []claudesessionwatch.Host {
	hosts := c.events.in.Hosts(ctx)
	out := make([]claudesessionwatch.Host, len(hosts))
	for i, h := range hosts {
		out[i] = claudesessionwatch.Host{Name: h.Name, Connected: h.Local || h.Connected}
	}
	return out
}

type botStatusEmitter struct{ c *core }

func (e botStatusEmitter) EmitBotStatus(ctx context.Context, bot string) {
	if err := e.c.events.sink.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

type projectChanges struct{ c *core }

func (p projectChanges) ProjectChanged(ctx context.Context) {
	if err := p.c.bus.Emit(ctx, eventbus.KindProjectChanged, map[string]any{}); err != nil {
		slog.Warn("project_changed not emitted", "error", err)
	}
}

func buildEventsRuntime(c *core) (*eventsRuntime, error) {
	in := c.events.in
	store := events.Store{S: c.store}
	status, err := events.NewStatusPath(events.StatusDeps{
		Registry:       c.events.registry,
		Store:          store,
		Sessions:       in.Sessions,
		Tasks:          c.rt.BgTasks,
		Receipt:        in.Receipt,
		DangerousRm:    in.DangerousRm,
		DangerousBlock: in.DangerousBlock,
		Observers:      in.Observers,
		Emitter:        botStatusEmitter{c},
		Stall:          in.Stall,
		Nudge:          in.Nudge,
		Survey:         in.Survey,
		CodexNotice:    in.CodexNotice,
		ChildAlerts:    in.ChildAlerts,
		CodexMigration: in.CodexMigration,
		BlockedReasons: in.BlockedReasons,
		CodexQuestions: in.CodexQuestions,
		FalseBlocked:   in.FalseBlocked,
		SessionPause:   in.SessionPause,
		ExternalTurns:  in.ExternalTurns,
		RemoteDrain:    in.RemoteDrain,
		Fallback:       in.Fallback,
		Prompt:         in.Prompt,
		Composer:       in.Composer,
		Queue:          in.Queue,
		Restart:        in.Restart,
		Transcript:     in.Transcript,
	})
	if err != nil {
		return nil, err
	}
	closer, err := events.NewCloseHandler(events.CloseDeps{
		Registry:  c.events.registry,
		Store:     store,
		Sessions:  in.Sessions,
		Runs:      in.RunSessions,
		Exits:     in.Exits,
		Projects:  projectChanges{c},
		Reconcile: in.Reconcile,
		Tasks:     c.rt.BgTasks,
	})
	if err != nil {
		return nil, err
	}
	global, err := events.NewGlobal(events.GlobalDeps{
		Close:                 closer,
		Sessions:              in.Sessions,
		Tasks:                 c.rt.BgTasks,
		Lifetime:              c.lifetime(),
		MainConnected:         in.MainConnected,
		DefaultConnected:      in.DefaultConnected,
		SyncDefault:           in.SyncDefault,
		RefreshHerdrVersion:   in.RefreshHerdrVersion,
		RecoverAfterReconnect: c.events.reconnect.Recover,
		ReconcileAndAutostart: in.ReconcileAndAutostart,
		WantsReconcile:        in.WantsReconcile,
		RequestImmediatePass:  in.RequestImmediatePass,
	})
	if err != nil {
		return nil, err
	}
	titles, err := events.NewTitlePoller(events.TitleDeps{
		Hosts:            in.Hosts,
		SessionFor:       in.Sessions.SessionFor,
		Poll:             in.PollTitles,
		MainSession:      in.MainSession,
		DefaultConnected: in.DefaultIsUp,
	})
	if err != nil {
		return nil, err
	}
	sessions, err := claudesessionwatch.NewWatcher(c.store, claudesessionwatch.Real{
		Exec:             c.hostScript,
		ClaudeIdentities: in.ClaudeIdentities,
		ConfigDir:        in.IdentityConfigDir,
	}, c.sessionWatchHosts, c.rt.Clock.Now)
	if err != nil {
		return nil, err
	}
	upstream, err := buildUpstreamRunner(c)
	if err != nil {
		return nil, err
	}
	updates, err := buildUpdateWatcher(c, upstream)
	if err != nil {
		return nil, err
	}
	return &eventsRuntime{
		c:           c,
		titles:      titles,
		sessions:    sessions,
		upstream:    upstream,
		updates:     updates,
		statusLines: events.NewStatusLines(c.rt.BotLock, in.StatusProcessor, c.rt.BgTasks),
		status:      status,
		closer:      closer,
		global:      global,
		worker:      events.NewWorker(hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}, in.HookProcessor),
	}, nil
}

func (r *eventsRuntime) SubmitStatusLine(body hookrecv.HookBody) {
	r.statusLines.Submit(r.c.lifetime(), body)
}

func (r *eventsRuntime) WatchPane(host, session, pane string) {
	r.c.events.registry.WatchPane(r.c.lifetime(), events.PaneWatch{
		Key:      events.PaneKey{Host: host, Session: session, Pane: pane},
		Sessions: r.c.events.in.Sessions,
		Hooks:    r.status,
	})
}

func (r *eventsRuntime) SpawnGlobal(host, session string) {
	loop := events.GlobalLoop{
		Host:     host,
		Session:  session,
		Role:     events.RoleFor(host, session, r.c.events.in.MainSession()),
		Sessions: r.c.events.in.Sessions,
		Hooks:    r.global,
	}
	r.c.events.registry.StartGlobal(r.c.lifetime(), host, session, loop.Run)
}

func (r *eventsRuntime) SpawnGlobalForHost(ctx context.Context, host string) {
	session, ok := r.c.events.in.Sessions.SessionFor(ctx, host)
	if !ok {
		slog.Warn("cannot start global subscription without a configured session", "host", host)
		return
	}
	r.SpawnGlobal(host, session)
}

func (r *eventsRuntime) runGlobal(ctx context.Context) {
	main := r.c.events.in.MainSession()
	r.SpawnGlobalForHost(ctx, events.LocalHost)
	if main != defaultSession {
		r.SpawnGlobal(events.LocalHost, defaultSession)
	}
	<-ctx.Done()
	r.c.events.registry.StopAll()
}

func (r *eventsRuntime) loops() []loop {
	return []loop{
		{name: "events-global", run: r.runGlobal},
		{name: "hook-inbox-worker", restartable: true, run: r.worker.Run},
		{name: "status-repair", run: r.status.RunRepairLoop},
		{name: "title-poller", restartable: true, run: r.titles.Run},
		{name: "claude-session-watch", restartable: true, run: r.sessions.Run},
		{name: "upstream-update", restartable: true, run: r.upstream.Run},
		{name: "update-watcher", restartable: true, run: r.updates.Run},
	}
}

type shadowSink struct{ *eventbus.Sink }

func (shadowSink) PortMode() ports.Mode { return ports.ModeReplay }

type shadowTurns struct{ *eventbus.Turns }

func (shadowTurns) PortMode() ports.Mode { return ports.ModeReplay }

func wireEventBus(c *core) error {
	c.events.sink = &eventbus.Sink{Bus: c.bus, BotStatus: func(ctx context.Context, bot ports.BotID) error {
		if p := c.events.project; p != nil {
			return p.Emit(ctx, bot)
		}
		return ports.NewPortError(ports.PortUnavailable, "bot status projection is not wired")
	}}
	c.events.turns = &eventbus.Turns{Bus: c.turns, DB: c.conn, Changed: func(ctx context.Context, turn ports.TurnID) error {
		if f := c.events.in.TurnChanged; f != nil {
			return f(ctx, turn)
		}
		return ports.NewPortError(ports.PortUnavailable, "turn projection is not wired")
	}}
	c.rt.EventSink = shadowSink{c.events.sink}
	c.rt.TurnEvents = shadowTurns{c.events.turns}
	c.events.registry = events.NewRegistry()
	c.events.reconnect = &reconnectRecovery{c: c}
	return nil
}

func wireEvents(c *core) error {
	c.bindLivesweep()
	var token auth.Token
	if d := deps.Current(); d != nil {
		token = d.UIToken
	}
	handler, err := ws.New(ws.Options{Bus: c.bus, Background: c.state.Background, UIToken: token})
	if err != nil {
		return err
	}
	c.events.ws = handler
	if len(openFields(c.events.status)) == 0 && c.rt.HostRuntime != nil {
		c.events.project = botstatus.New(botstatus.Deps{
			Store:      c.store,
			Counts:     c.events.status.Counts,
			Overlay:    c.events.status.Overlay,
			CacheClock: c.events.status.CacheClock,
			Clock:      c.rt.Clock,
			Flags:      c.events.status.Flags,
			LimitHits:  c.events.status.LimitHits,
			Hosts:      c.rt.HostRuntime,
			Events:     c.bus,
		})
	}
	if c.events.project == nil || len(c.events.openInputs()) > 0 {
		return nil
	}
	runtime, err := buildEventsRuntime(c)
	if err != nil {
		return err
	}
	c.events.runtime = runtime
	c.loops = append(c.loops, runtime.loops()...)
	return nil
}

func openFields(in any) []string {
	var open []string
	v := reflect.ValueOf(in)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsNil() {
			open = append(open, v.Type().Field(i).Name)
		}
	}
	sort.Strings(open)
	return open
}

func (w *eventsWiring) openInputs() []string { return openFields(w.in) }

func pendingProblems(in any, path, table string, pending map[string]string) []string {
	var problems []string
	open := map[string]bool{}
	for _, name := range openFields(in) {
		open[name] = true
		if _, ok := pending[name]; !ok {
			problems = append(problems, path+"."+name+" 是 nil，也沒登記在 "+table)
		}
	}
	t := reflect.TypeOf(in)
	for name, owner := range pending {
		if _, ok := t.FieldByName(name); !ok {
			problems = append(problems, table+" 登記了不存在的欄位 "+name)
		} else if !open[name] {
			problems = append(problems, path+"."+name+" 已接上，請把它從 "+table+" 移除（原登記 "+owner+"）")
		}
	}
	return problems
}

func (w *eventsWiring) inputProblems() []string {
	problems := pendingProblems(w.in, "events.in", "pendingEventInputs", pendingEventInputs)
	problems = append(problems, pendingProblems(w.status, "events.status", "pendingStatusInputs", pendingStatusInputs)...)
	return append(problems, pendingProblems(w.recovery, "events.recovery", "pendingRecoveryInputs", pendingRecoveryInputs)...)
}

var liveWS atomic.Pointer[ws.Handler]

func serveWS(w http.ResponseWriter, r *http.Request) {
	h := liveWS.Load()
	if h == nil || !deps.P2GroupEnabled(wsGroup) {
		deps.Proxy(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

func init() {
	routes.Register(http.MethodGet, "/ws", http.HandlerFunc(serveWS))
}

func (c *core) publishWS() {
	liveWS.Store(c.events.ws)
	if deps.P2GroupEnabled(wsGroup) {
		deps.SetEmitter(&deps.Emitter{Local: func(ctx context.Context, kind string, payload any) error {
			return c.bus.Emit(ctx, kind, payload)
		}})
	}
}
