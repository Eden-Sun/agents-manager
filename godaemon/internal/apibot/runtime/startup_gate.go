package runtime

import (
	"context"
	"log/slog"
	"sync/atomic"
)

const (
	gatePending int32 = iota
	gateReady
	gateQuarantined
	gateRunning
)

type StartupGate struct{ state atomic.Int32 }

func NewStartupGate() *StartupGate { return &StartupGate{} }

func (g *StartupGate) Ready() bool { return g.state.Load() == gateReady }

type StartupSteps interface {
	StartupReady() bool
	ShuttingDown() bool
	HasAPIBots(ctx context.Context) (bool, error)
	RecoverAll(ctx context.Context) (code string)
	Prune(ctx context.Context) (code string)
}

func (g *StartupGate) Barrier(ctx context.Context, steps StartupSteps) {
	if !g.state.CompareAndSwap(gatePending, gateRunning) {
		return
	}
	reason := ""
	switch {
	case steps.StartupReady() || steps.ShuttingDown():
		reason = "api_startup_not_exclusive"
	default:
		has, err := steps.HasAPIBots(ctx)
		switch {
		case err != nil:
			reason = "api_startup_storage"
		case has:
			if reason = steps.RecoverAll(ctx); reason == "" {
				reason = steps.Prune(ctx)
			}
		}
	}
	if reason == "" && (steps.StartupReady() || steps.ShuttingDown()) {
		reason = "api_startup_not_exclusive"
	}
	if reason == "" {
		g.state.Store(gateReady)
		slog.Info("API bot startup recovery", "reason", "api_startup_ready")
		return
	}
	g.state.Store(gateQuarantined)
	slog.Info("API bot startup recovery", "reason", reason)
}
