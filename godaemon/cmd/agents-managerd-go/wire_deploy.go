package main

import (
	"context"
	"runtime/debug"

	apideploy "github.com/Eden-Sun/agents-manager/godaemon/internal/api/deploy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	orderDeployWait  = 220
	buildShortSHALen = 9
	vcsRevisionKey   = "vcs.revision"
)

type deployWiring struct {
	now  *deploynow.Service
	wait *deploywait.Service
}

func wireDeploy(c *core) error {
	full := buildSHAFull()
	live := full
	if full != deploynow.UnknownSHA {
		live = full[:min(len(full), buildShortSHALen)]
	}
	w := deployWiring{
		now: &deploynow.Service{
			Store: c.store, Git: deploynow.ExecGit{}, Actions: shadowDeployActions{deny: c.deny}, FS: c.rt.LocalFS, Spawner: c.state.Background,
			Emit: c.apiEmit, Exe: c.rt.RuntimeMeta.ExePath, DataDir: c.shadowRoot, LiveSHA: live,
		},
		wait: &deploywait.Service{Store: c.store, FS: c.rt.LocalFS, Emit: c.apiEmit, DataDir: c.shadowRoot, RunningSHA: live},
	}
	c.deploy = w
	w.now.Safety = func(ctx context.Context) (map[string]any, error) {
		return c.deployMaint().Safety(ctx, nil, nil, nil)
	}
	c.loops = append(c.loops, loop{name: deploywait.LoopName, run: w.wait.RunTicker})
	c.recover = append(c.recover, step{order: orderDeployWait, name: deploywait.StartupStep, run: w.wait.Startup})
	apideploy.Configure(apideploy.Runtime{
		Store: c.store, Now: w.now, Wait: w.wait, Prompt: c.lcSend.send.Orchestrator, RunningSHAFull: full,
		Acquire: func(ctx context.Context, req maint.AcquireRequest) (map[string]any, error) {
			return c.deployMaint().Acquire(ctx, req)
		},
		Unwired: func(route string) []string {
			if route == apideploy.RouteProbe {
				return c.lcSend.gaps()
			}
			return nil
		},
	})
	c.onShutdown = append(c.onShutdown, apideploy.Reset)
	return nil
}

func (c *core) deployMaint() maint.Deps {
	d := c.sup.w.Maint
	d.Probes = deployProbes{HostProbes: d.Probes, now: c.deploy.now}
	d.Account = deployAccount{LocalAccountView: d.Account, escalated: c.deploy.userEscalated}
	d.CodeCommits = nil
	return d
}

func (w deployWiring) userEscalated(approvalID string) bool {
	ctx := context.Background()
	a, err := store.ApprovalByID(ctx, w.now.Store, approvalID)
	if err != nil || a == nil {
		return false
	}
	return w.wait.UserEscalatedFor(*a) || w.now.RequestedFor(ctx, *a)
}

type deployProbes struct {
	ports.HostProbes
	now *deploynow.Service
}

func (p deployProbes) DeployBehind(ctx context.Context) (ports.DeployBehindInfo, error) {
	return p.now.DeployBehind(ctx)
}

type deployAccount struct {
	ports.LocalAccountView
	escalated func(approvalID string) bool
}

func (a deployAccount) DeployUserEscalated(approvalID string) bool { return a.escalated(approvalID) }

type shadowDeployActions struct{ deny *denyPort }

var _ deploynow.Actions = shadowDeployActions{}

func (a shadowDeployActions) Kick(context.Context) error { return a.deny.refuse("deploy kick") }

func (a shadowDeployActions) FetchMain(context.Context, string) error {
	return a.deny.refuse("deploy git fetch")
}

func (a shadowDeployActions) WriteRequest(context.Context, string, []byte) error {
	return a.deny.refuse("deploy request write")
}

func (a shadowDeployActions) RemoveRequest(context.Context, string) error {
	return a.deny.refuse("deploy request remove")
}

func buildSHAFull() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == vcsRevisionKey && s.Value != "" {
				return s.Value
			}
		}
	}
	return deploynow.UnknownSHA
}
