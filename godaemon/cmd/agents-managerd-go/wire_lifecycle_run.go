package main

import (
	"context"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	runnerswire "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimeoverlay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type lifecycleRunWiring struct {
	run    *runwire.Run
	start  *start.Service
	stop   *stop.Service
	purger *stop.Purger
	counts *lcaux.BackgroundCounts
	alerts *lcaux.AlertState
	peers  *runwire.Peers
	auth   *runAuthority

	launcher *runwire.LauncherSources
	guards   runwire.GuardRefresher

	captureHookless func(ctx context.Context, runID ports.RunID, bot ports.BotID, seed bool) error
}

var runGaps = map[string]string{
	"peers.Messages":      "W1D #2529：messages.Service",
	"peers.Idle":          "W1D #2529：stuckturns.Service.Timers",
	"peers.StartHerdr":    "W6 #2525：start.HerdrClient 用 herdr.* 型別，shadow 的 ReplayHerdr 接不上",
	"peers.StartLauncher": "#2490：Launcher 已接；還缺 StartupDigest（proj 的 ledger 摘要，指派 c.lcRun.launcher.StartupDigest）、Options.InterruptHook（claude 安裝版本快照）、模型清單的 codex app-server spawner 與遠端 agy pane 探測；fork_from、child_reconcile_safety 由 L9 做",
	"agy-images-collect":  "地基缺口：Rust agy_images_collect 尚無 Go 實作，迴圈不登記",
	"guards.Spawn":        "W2 #2521：遠端守門熱更新已建好，host 領域把 c.hosts.conns.peers.AfterTighten 指到 c.lcRun.guards.Spawn",
	"survey-watcher":      "地基缺口：Rust tui_prompts::spawn_survey_watcher 尚無 Go 實作，迴圈不登記",
}

type runAuthority struct {
	get func() runwire.Authority
}

func (a *runAuthority) set(get func() runwire.Authority) { a.get = get }

func (a *runAuthority) current() runwire.Authority {
	if a.get == nil {
		return nil
	}
	return a.get()
}

type replayParser struct{ ports.CaptureParser }

func (replayParser) PortMode() ports.Mode { return ports.ModeReplay }

func wireLifecycleRun(c *core) error {
	peers := &runwire.Peers{EmitDaemonStatus: c.emitDaemonStatus}
	auth := &runAuthority{}
	c.rt.CaptureParser = replayParser{claude.NewParser()}
	path := os.Getenv("PATH")
	home, _ := os.UserHomeDir()
	base := &runwire.Base{
		RT:       &c.rt,
		Store:    c.store,
		State:    c.state,
		Auth:     runwire.LateAuthority{Get: auth.current},
		Holds:    c.holds,
		Counts:   c.bgCounts,
		Intents:  &intents.Store{Core: c.store, Inbox: intents.SupervisorInbox{}},
		DataDir:  c.rt.RuntimeMeta.DataDir(),
		Home:     home,
		GrokHome: os.Getenv("GROK_HOME"),
		FoldersRoot: func() (*string, error) {
			cfg, err := c.hosts.cfg.Get()
			if err != nil {
				return nil, err
			}
			return cfg.Share.FoldersRoot, nil
		},
		Peers: peers,
	}
	launcher := c.launcherSources(base)
	run, err := runwire.Build(base, runwire.Options{
		ReadDB: c.conn, Isolated: c.rt.RuntimeMeta.Isolated(), DaemonPATH: &path, DefaultFlag: c.hosts.sessions.DefaultConnected,
		Identities: func(ctx context.Context, host string) []tools.Identity {
			list, err := launcher.Identities(ctx, host)
			if err != nil {
				c.log.Warn("identities unreadable", "host", host, "error", err)
			}
			return list
		},
		InstallLocalShim: func(ctx context.Context, botDir string, names []string) (string, error) {
			return herdrshim.InstallLocal(ctx, c.rt.LocalFS, botDir, names)
		},
		RoleOverlayEnv: func(ctx context.Context, bot db.Bot) (map[string]string, error) {
			o, err := runtimeoverlay.For(ctx, c.conn, bot)
			return o.Env, err
		},
	})
	if err != nil {
		return err
	}
	peers.StartLauncher = func() start.Launcher { return run.StartLauncher(launcher) }
	c.lcRun = lifecycleRunWiring{
		run: run, start: run.Start, stop: run.Stop, purger: run.Purger,
		counts: base.Counts, alerts: run.AlertState, peers: peers, auth: auth,
		launcher: launcher, guards: c.guardRefresher(run),
	}
	auth.set(func() runwire.Authority { return c.hosts.auth })
	if err := wireLifecycleRunStart(c, run); err != nil {
		return err
	}
	c.events.in.ChildAlerts = runChildAlerts{c}
	c.events.in.Exits = runExits{c}
	c.events.in.DefaultConnected = run.SetDefaultConnected
	c.events.in.SyncDefault = run.SyncDefault
	for _, l := range run.Loops() {
		if _, gap := runGaps[l.Name]; gap {
			continue
		}
		c.loops = append(c.loops, loop{name: l.Name, restartable: l.Restartable, run: l.Run})
	}
	for _, s := range run.Recover() {
		c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
	}
	return nil
}

func (c *core) guardRefresher(run *runwire.Run) runwire.GuardRefresher {
	return runwire.GuardRefresher{
		Run: run,
		Connected: func(_ context.Context, host string) bool {
			st, ok := c.hosts.link.StatusOf(host)
			return ok && st.Connected
		},
		InterruptHook: func(_ context.Context, host string) *bool {
			if c.events.runtime == nil || c.events.runtime.upstream == nil {
				return nil
			}
			v, ok := c.events.runtime.upstream.Watch.InstalledClaudeVersion(host)
			if !ok {
				return nil
			}
			has := upstreamupdate.ClaudeHasInterruptHook(&v)
			return &has
		},
		SetPending: func(host string, pending []setup.GuardPending) {
			list := make([]hostwire.PendingRestart, len(pending))
			for i, p := range pending {
				list[i] = hostwire.PendingRestart(p)
			}
			c.hosts.guards.SetHost(host, list)
		},
	}
}

func (c *core) launcherSources(base *runwire.Base) *runwire.LauncherSources {
	config := func() []tools.Identity {
		cfg, err := c.hosts.cfg.Get()
		if err != nil {
			return nil
		}
		return cfg.Identities
	}
	return &runwire.LauncherSources{
		Share: func() admin.PrepareDeps { return c.share.prepare },
		Identities: func(_ context.Context, host string) ([]tools.Identity, error) {
			cfg, err := c.hosts.cfg.Get()
			if err != nil {
				return nil, err
			}
			seen, known := c.hosts.tools.Snapshot(host)
			return tools.IdentitiesForHost(cfg.Identities, host, seen.ShellIdentities, known), nil
		},
		Models: base.ModelsFrom(runwire.ModelSources{
			Cache: func() *runaux.ModelsCache { return c.run.modelsCache },
			Prefs: func() runaux.KindPrefs { return c.run.kindPrefs },
			Tools: runnerswire.Tools{View: c.hosts.tools, Config: config, Homes: c.hosts.auth},
			Hosts: runaux.AuthorityHostTable{Auth: c.hosts.auth, Hosts: c.hosts.auth},
		}),
	}
}

type runChildAlerts struct{ c *core }

func (a runChildAlerts) OnChildBlocked(run db.Run) {
	a.c.lcRun.run.OnChildBlocked(a.c.lifetime(), run)
}

func (a runChildAlerts) Forget(bot string) { a.c.lcRun.alerts.Forget(bot) }

type runExits struct{ c *core }

func (e runExits) MarkRunExited(ctx context.Context, runID, reason string) bool {
	return e.c.lcRun.run.MarkRunExited(ctx, runID, reason)
}
