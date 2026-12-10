package main

import (
	"context"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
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
}

var runGaps = map[string]string{
	"hostauth":            "W6 #2525：hostauth.Manager 進 core 後指派 c.lcRun.auth.set",
	"peers.Messages":      "W1D #2529：messages.Service",
	"peers.Idle":          "W1D #2529：stuckturns.Service.Timers",
	"peers.Queue":         "W1B #2519：queue.Service（flush、revoke、MarkRunExited）",
	"peers.Prompt":        "W1B #2519：prompt.Orchestrator／Prompts／Nudger",
	"peers.StopAPIBots":   "W4 #2523：apibot runtime",
	"peers.StartHerdr":    "W6 #2525：start.HerdrClient 用 herdr.* 型別，shadow 的 ReplayHerdr 接不上",
	"peers.StartLauncher": "地基缺口：Rust start 的 Launcher（pane_env、cage、persona）、fork_from、child_reconcile_safety 尚無 Go 編排",
	"setup remote hooks":  "地基缺口：遠端 codex／agy hook 安裝與遠端 kill guard 腳本尚無 Go 實作（本機三種已接上，#2549）",
	"shim refresh":        "地基缺口：herdr／cargo／kill shim 內容尚無 Go 實作，復原步驟 150 不登記",
	"agy-images-collect":  "地基缺口：Rust agy_images_collect 尚無 Go 實作，迴圈不登記",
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
	peers := &runwire.Peers{}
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
		Intents:  &intents.Store{Core: c.store, Inbox: intents.SupervisorInbox{}},
		DataDir:  c.rt.RuntimeMeta.DataDir(),
		Home:     home,
		GrokHome: os.Getenv("GROK_HOME"),
		Peers:    peers,
	}
	run, err := runwire.Build(base, runwire.Options{ReadDB: c.conn, Isolated: c.rt.RuntimeMeta.Isolated(), DaemonPATH: &path})
	if err != nil {
		return err
	}
	c.lcRun = lifecycleRunWiring{
		run: run, start: run.Start, stop: run.Stop, purger: run.Purger,
		counts: base.Counts, alerts: run.AlertState, peers: peers, auth: auth,
	}
	for _, l := range run.Loops() {
		if _, gap := runGaps[l.Name]; gap {
			continue
		}
		c.loops = append(c.loops, loop{name: l.Name, restartable: l.Restartable, run: l.Run})
	}
	for _, s := range run.Recover() {
		c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
	}
	c.events.in.ChildAlerts = runChildAlerts{c}
	c.events.in.Exits = runExits{c}
	c.events.in.DefaultConnected = run.SetDefaultConnected
	c.events.in.SyncDefault = run.SyncDefault
	c.events.in.BlockedReasons = run.Blocked
	c.events.in.CodexQuestions = run.CodexQuestions
	c.events.in.CodexMigration = runCodexMigration{c}
	return nil
}

type runCodexMigration struct{ c *core }

func (m runCodexMigration) OnBlocked(run db.Run) {
	m.c.lcRun.run.CodexMigration.OnBlocked(m.c.lifetime(), run)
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
