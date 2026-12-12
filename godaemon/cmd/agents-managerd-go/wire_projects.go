package main

import (
	"context"
	"log/slog"
	"os"

	apigithub "github.com/Eden-Sun/agents-manager/godaemon/internal/api/github"
	apiledger "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	gh "github.com/Eden-Sun/agents-manager/godaemon/internal/github"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger/ingest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projecthooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ledgerreminders"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	githubDetectOrder = 185
	githubDetectStep  = "github detect_all"
)

var projectsGaps = map[string]string{
	"hooks.Reconcile":   "life：c.lcRun.peers.Reconcile（reconcile.Runner）沒有人建；未接前回 projecthooks.ErrReconcileNotWired",
	"github.HostDetect": "life：reconcile.HostPassDeps.Survey 的 SpawnDetectGithubHost 要給 c.projects.scan；未接前遠端主機連上後不掃 GitHub origin",
	"ledger.Deploy":     "cut：只有 ModeLive 的 core 由 wireLedgerDeploy 呼叫 ConfigureDeploy；影子模式不設（buildSHAFull 與 ExePath 是 Go 執行檔自己的，不是線上 daemon 的），需要 deploy_state 的回應轉 Rust",
	"git.Live":          "cut：projgit 只收 live 的 HostExec；影子模式一律轉 Rust，切到 live 的 core 自動接上",
	"peers.Quotas":      "misc（#2564 M10）：quota.Store 單一實例與 runnersPeersOf 的 quotaIDs／quotaHosts；同一顆要同時放進 c.run.quotaStore 與 c.lcObs.peers.quotas，且早於 projects_api",
	"members.Config":    "bots：api/core.Runtime.Config（ConfigWriter）沒有實作，建立、改、刪專案與 bot 回 503 not_wired",
	"members.Creation":  "bots：api/core.Runtime.Creation（BotCreation）沒有人接",
	"members.Patching":  "bots：api/core.Runtime.Patching（BotPatching）沒有人接",
}

type projectsWiring struct {
	github    *gh.Detector
	scan      gh.HostScan
	hooks     projecthooks.Hooks
	ingest    *ingest.Service
	reminders *ledgerreminders.Runner
}

func init() {
	allowedNil["projects.github"] = "依賴不齊或模式不一致時 github 群組留在 Rust、不建 Detector；見 wireProjectGitHub"
	allowedNil["projects.reminders"] = "HerdrPort 的模式與 RuntimeSet 不一致時不建，避免對真 pane 送提醒；見 wireProjectLedger"
}

func wireProjects(c *core) error {
	c.projects = projectsWiring{hooks: projecthooks.Hooks{Store: c.store, Relay: projectRelay{c}, Reconcile: projectReconcile{c}}}
	wireProjectGitHub(c)
	wireLedgerDeploy(c)
	return wireProjectLedger(c)
}

func wireProjectGitHub(c *core) {
	if problem := projectsModeProblem(c.rt.Mode, "HostExec", c.rt.HostExec); problem != "" {
		apigithub.Reset()
		slog.Info("github 群組維持轉 Rust", "reason", problem)
		return
	}
	d := gh.NewDetector(gh.Deps{
		Store: c.store, Exec: c.rt.HostExec, Auth: c.hosts.auth, Remote: c.remoteHostCfg, Events: c.bus, Clock: c.rt.Clock,
		Cache: gh.NewCache(), Issues: gh.NewIssuesCache(), Submodules: gh.NewSubmodulesCache(),
	})
	if !apigithub.Configure(d) {
		slog.Info("github 群組維持轉 Rust", "reason", "Detector 的依賴不齊")
		return
	}
	c.onShutdown = append(c.onShutdown, apigithub.Reset)
	c.projects.github = d
	c.projects.scan = gh.HostScan{Detector: d, Registry: gh.NewRegistry(), Spawn: c.state.Background, Shutdown: c.lifetime()}
	c.projects.hooks.GitHub = d
	c.api.state.GitHub = d.GitHub
	c.recover = append(c.recover, step{order: githubDetectOrder, name: githubDetectStep, run: func(context.Context) error {
		c.projects.scan.DetectAll(c.lifetime())
		return nil
	}})
}

func wireProjectLedger(c *core) error {
	in, err := ingest.New(ingest.Deps{
		Store: c.store, AutoIngest: c.ledgerAutoIngest,
		Emit: func(_ context.Context, kind string, payload map[string]any) { c.apiEmit(kind, payload) },
	})
	if err != nil {
		return err
	}
	c.projects.ingest = in
	c.lcSend.peers.IngestUserPrompt = in.IngestUserPrompt
	c.lcRun.launcher.StartupDigest = c.ledgerStartupDigest
	if problem := projectsModeProblem(c.rt.Mode, "HerdrPort", c.rt.HerdrPort); problem != "" {
		slog.Info("承諾帳本提醒不接", "reason", problem)
		return nil
	}
	c.projects.reminders, err = ledgerreminders.New(ledgerreminders.Deps{
		Store: c.store, Turns: c.lcSend.send.Orchestrator, Deputies: projectRelay{c}, Alerts: ledgerreminders.InboxAlerts{Store: c.store}, Clock: c.rt.Clock,
	})
	return err
}

func wireLedgerDeploy(c *core) {
	apiledger.ResetDeploy()
	if c.rt.Mode != ports.ModeLive {
		return
	}
	if problem := projectsModeProblem(c.rt.Mode, "HostExec", c.rt.HostExec); problem != "" {
		slog.Warn("承諾帳本的 deploy_state 維持轉 Rust", "reason", problem)
		return
	}
	home, _ := os.UserHomeDir()
	sha := buildSHAFull()
	if !apiledger.ConfigureDeploy(&ledger.Deploy{
		Exec: c.rt.HostExec, Hosts: c.hosts.auth, FS: c.rt.LocalFS, Exe: c.rt.RuntimeMeta.ExePath(), Home: home,
		LiveSHA: func(context.Context) (string, bool) { return sha, sha != deploynow.UnknownSHA },
	}) {
		slog.Warn("承諾帳本的 deploy_state 維持轉 Rust", "reason", "ledger.Deploy 的依賴不齊")
		return
	}
	c.onShutdown = append(c.onShutdown, apiledger.ResetDeploy)
}

func projectsModeProblem(mode ports.Mode, name string, port ports.ModeMarker) string {
	if port == nil {
		return name + " 還沒接上"
	}
	if got := port.PortMode(); got != mode {
		return name + " 的 PortMode 是 " + string(got) + "，RuntimeSet 是 " + string(mode)
	}
	return ""
}

func (w projectsWiring) forgetHost(ctx context.Context, host string) {
	if w.github != nil {
		w.github.ForgetHost(ctx, host)
	}
}

func (w projectsWiring) sweepReminders(ctx context.Context) {
	if w.reminders != nil {
		w.reminders.Sweep(ctx)
	}
}

func (c *core) remoteHostCfg(host string) (hosts.HostCfg, bool) {
	entry, ok := c.hosts.auth.Resolve(host)
	return entry.Cfg, ok
}

func (c *core) ledgerAutoIngest(context.Context) bool {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("[ledger] auto_ingest is unreadable; the message is not added to the ledger", "error", err)
		return false
	}
	return cfg.Ledger.AutoIngest
}

func (c *core) ledgerStartupDigest(ctx context.Context, projectID, botID string) (string, bool, error) {
	var section *string
	err := c.store.Read(func(q db.CoreConn) (err error) {
		section, err = ledger.StartupDigestFor(ctx, q, projectID, botID)
		return err
	})
	if err != nil || section == nil {
		return "", false, err
	}
	return *section, true, nil
}

type projectRelay struct{ c *core }

var (
	_ projecthooks.Relay       = projectRelay{}
	_ ledgerreminders.Deputies = projectRelay{}
)

func (p projectRelay) Denial(ctx context.Context, turnID string) (*relay.Denial, error) {
	return p.c.api.relay.deps.Denial(ctx, turnID)
}

func (p projectRelay) WithdrawTurn(ctx context.Context, turnID string, den *relay.Denial) (bool, error) {
	return p.c.api.relay.deps.WithdrawTurn(ctx, turnID, den)
}

func (p projectRelay) Acting(ctx context.Context, botID string) bool {
	return p.c.api.relay.deps.Acting(ctx, botID)
}

type projectReconcile struct{ c *core }

var _ projecthooks.Reconciler = projectReconcile{}

func (p projectReconcile) ReconcileHost(ctx context.Context, host string) error {
	if r := p.c.reconcileRunner(); r != nil {
		return r.ReconcileHost(ctx, host)
	}
	return projecthooks.ErrReconcileNotWired
}
