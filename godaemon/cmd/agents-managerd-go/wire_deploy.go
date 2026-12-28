package main

import (
	"context"
	"sync"
	"time"

	apideploy "github.com/Eden-Sun/agents-manager/godaemon/internal/api/deploy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/buildid"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywhatsnew"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	orderDeployWait  = 220
	buildShortSHALen = 9
)

type deployWiring struct {
	now      *deploynow.Service
	wait     *deploywait.Service
	whatsNew *deploywhatsnew.Service
}

func wireDeploy(c *core) error {
	full := buildSHAFull()
	live := full
	if full != deploynow.UnknownSHA {
		live = full[:min(len(full), buildShortSHALen)]
	}
	w := deployWiring{
		now: &deploynow.Service{
			Store: c.store, Git: c.outbound.deployGit, Actions: c.outbound.deployActions, FS: c.rt.LocalFS, Spawner: c.state.Background,
			Emit: c.apiEmit, Exe: c.rt.RuntimeMeta.ExePath, DataDir: c.dataRoot(), LiveSHA: live,
		},
		wait: &deploywait.Service{Store: c.store, FS: c.rt.LocalFS, Emit: c.apiEmit, DataDir: c.dataRoot(), RunningSHA: live,
			PhoneBlocks: c.phone.Blocks, Kick: func(ctx context.Context) error { return c.outbound.deployActions.Kick(ctx) }},
		whatsNew: &deploywhatsnew.Service{
			Git: c.outbound.deployGit, FS: c.rt.LocalFS, Exe: c.rt.RuntimeMeta.ExePath, DataDir: c.dataRoot(), RunningSHAFull: full,
		},
	}
	c.deploy = w
	c.api.state.DeployWait = func(context.Context) any { return w.wait.View() }
	w.now.Safety = func(ctx context.Context) (map[string]any, error) {
		return c.sup.w.Maint.Safety(ctx, nil, nil, nil)
	}
	var startPhone sync.Once
	c.loops = append(c.loops, loop{name: deploywait.LoopName, restartable: true, run: func(ctx context.Context) {
		startPhone.Do(func() { c.phone.StartAt(time.Now()) })
		w.wait.RunTicker(ctx)
	}})
	c.recover = append(c.recover, step{order: orderDeployWait, name: deploywait.StartupStep, run: w.wait.Startup})
	apideploy.Configure(apideploy.Runtime{
		Store: c.store, Now: w.now, Wait: w.wait, WhatsNew: w.whatsNew, Prompt: c.lcSend.send.Orchestrator, RunningSHAFull: full,
		Acquire: func(ctx context.Context, req maint.AcquireRequest) (map[string]any, error) {
			return c.sup.w.Maint.Acquire(ctx, req)
		},
		Safety: func(ctx context.Context, approvalID, owner string) (map[string]any, error) {
			return c.sup.w.Maint.Safety(ctx, nil, &approvalID, &owner)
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

func (w deployWiring) userEscalated(approvalID string) bool {
	ctx := context.Background()
	a, err := store.ApprovalByID(ctx, w.now.Store, approvalID)
	if err != nil || a == nil {
		return false
	}
	return w.wait.UserEscalatedFor(*a) || w.now.RequestedFor(ctx, *a)
}

func (w deployWiring) userInterruptCall(approvalID string) bool {
	ctx := context.Background()
	a, err := store.ApprovalByID(ctx, w.now.Store, approvalID)
	if err != nil || a == nil {
		return false
	}
	return w.wait.UserInterruptCallFor(*a)
}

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
	if rev, _ := buildid.Info(); rev != "" {
		return rev
	}
	return deploynow.UnknownSHA
}
