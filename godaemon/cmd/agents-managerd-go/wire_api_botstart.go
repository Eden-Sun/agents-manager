package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/restartcoalesce"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type apiBotStarts struct {
	c        *core
	restarts *restartcoalesce.Table
}

var (
	_ apicore.BotLifecycle     = apiBotStarts{}
	_ apicore.BotLifecycleGate = apiBotStarts{}
	_ start.APIBots            = startAPIBots{}
)

func wireAPIBotStart(c *core) error {
	c.lcRun.peers.StartAPIBots = func() start.APIBots {
		if c.apibot.apiStart == nil {
			return nil
		}
		return c.apibot.apiStart.API
	}
	c.lcSend.peers.IdleWakeLocked = func(ctx context.Context, bot ports.BotID, why string) error {
		return c.sup.w.IdleSleepWakeLocked(context.WithoutCancel(ctx), bot, why)
	}
	c.api.runtime.Bots = apiBotStarts{c: c, restarts: restartcoalesce.New()}
	c.api.runtime.RefuseHandedOff = runwire.StopRuntime{B: c.lcRun.run.Base}.RefuseHandedOff
	return apicore.Configure(c.api.runtime)
}

func (a apiBotStarts) LifecycleGate() error { return a.c.apiBotStartGate() }

func (a apiBotStarts) StartBotWith(ctx context.Context, botID string, opts ports.StartOpts) (string, error) {
	a.c.lcRun.start.ClearStartPause(botID)
	run, err := a.c.lcRun.start.StartBotWith(ctx, botID, opts)
	return run, apiUpstream(err)
}

func (a apiBotStarts) RestartBotWith(ctx context.Context, botID string, opts ports.StartOpts) (string, error) {
	a.c.lcRun.start.ClearStartPause(botID)
	run, err := a.c.lcRun.start.RestartBotWith(ctx, botID, opts)
	return run, apiUpstream(err)
}

func (a apiBotStarts) WakeIdleSleep(ctx context.Context, botID, reason string) (bool, error) {
	return a.c.sup.w.IdleSleepWake(ctx, botID, reason)
}

func (a apiBotStarts) AdmitRestart(ctx context.Context, botID string, opts ports.StartOpts) (*string, func(*string)) {
	return a.restarts.AdmitRestartContext(ctx, botID, opts)
}

func (a apiBotStarts) ForcedRestartDone(ctx context.Context, botID string) {
	cclass.ForcedRestartDone(ctx, a.c.hosts.cclass, botID)
}

func (a apiBotStarts) APINativeStart(ctx context.Context, botID string, mode apicore.APIStartMode) (apicore.APIStartResult, error) {
	native := apibotrt.StartMode{Required: mode.ResumeRequired}
	if mode.Fresh {
		native = apibotrt.StartMode{Fresh: &apibotrt.FreshTarget{SessionID: mode.SessionID, Generation: mode.Generation}}
	}
	res, err := a.c.apibot.native.Start(ctx, botID, native)
	if err != nil {
		return apicore.APIStartResult{}, apiStartError(err)
	}
	return apicore.APIStartResult{RunID: res.RunID, Resumed: res.Resumed}, nil
}

func apiStartError(err error) *apicore.APIStartError {
	var se apibotrt.StartError
	if !errors.As(err, &se) {
		return &apicore.APIStartError{Kind: apicore.APIStartUnconfirmed, Reason: err.Error()}
	}
	out := &apicore.APIStartError{Kind: apicore.APIStartUnconfirmed, Reason: se.Error(), RunID: se.RunID, From: se.From, To: se.To}
	switch se.Kind {
	case apibotrt.StartClearedButUnconfirmed:
		out.Kind = apicore.APIStartClearedButUnconfirmed
	case apibotrt.StartRefused:
		out.Kind = apicore.APIStartRefused
	case apibotrt.StartActiveRun:
		out.Kind = apicore.APIStartActiveRun
	case apibotrt.StartModelChanged:
		out.Kind = apicore.APIStartModelChanged
	case apibotrt.StartUnconfirmed:
	}
	return out
}

type startAPIBots struct{ native *apibotrt.Native }

func (s startAPIBots) NativeStart(ctx context.Context, bot ports.BotID, required bool) start.APIStart {
	res, err := s.native.Start(ctx, bot, apibotrt.StartMode{Required: required})
	if err == nil {
		return start.APIStart{RunID: res.RunID}
	}
	var se apibotrt.StartError
	if errors.As(err, &se) {
		switch se.Kind {
		case apibotrt.StartRefused:
			return start.APIStart{Refused: se.Reason}
		case apibotrt.StartActiveRun:
			return start.APIStart{ActiveRun: se.RunID}
		case apibotrt.StartModelChanged:
			return start.APIStart{ModelFrom: &se.From, ModelTo: &se.To}
		case apibotrt.StartUnconfirmed, apibotrt.StartClearedButUnconfirmed:
		}
	}
	return start.APIStart{Unexpected: true}
}
