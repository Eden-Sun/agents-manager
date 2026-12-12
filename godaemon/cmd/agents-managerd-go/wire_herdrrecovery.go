package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrrecovery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recoveryInputs struct {
	Authority   ports.HostAuthority
	PassLock    herdrrecovery.PassLock
	Restarter   herdrrecovery.Restarter
	Maintenance herdrrecovery.Maintenance
}

var pendingRecoveryInputs = map[string]string{
	"Authority":   "W6 #2525（hosts 的 HostAuthority：Fence／IsCurrent）",
	"PassLock":    "W2 #2521（reconcile.Runner.LockHostPass，與 reconcile 同一張 host pass 鎖）",
	"Restarter":   "W1A #2518（restart_bot_resume_native，沿用收到的 ctx）",
	"Maintenance": "host（daemon/src/herdr_upgrade.rs）：窗口已由 c.maint 提供，指派 c.maint.in.UpgradeRunning 後 wireHerdrMaint 會接上",
}

type reconnectRecovery struct {
	c     *core
	mu    sync.Mutex
	guard herdrrecovery.Guard
}

func (r *reconnectRecovery) service() (*herdrrecovery.Service, bool) {
	in := r.c.events.recovery
	if in.Authority == nil || in.PassLock == nil || in.Restarter == nil || in.Maintenance == nil {
		return nil, false
	}
	return herdrrecovery.New(herdrrecovery.Deps{
		Store:       r.c.store,
		Herdr:       r.c.rt.HerdrPort,
		Authority:   in.Authority,
		Maintenance: in.Maintenance,
		PassLock:    in.PassLock,
		Restarter:   in.Restarter,
		Clock:       r.c.rt.Clock,
		Events:      r.c.bus,
	}), true
}

func (r *reconnectRecovery) Recover(ctx context.Context, host, session string) {
	if host != herdrrecovery.LocalHost {
		return
	}
	svc, ok := r.service()
	if !ok {
		slog.Debug("herdr recovery is not wired yet", "host", host, "session", session)
		return
	}
	fence, err := r.c.events.recovery.Authority.Fence(ctx, ports.HostID(host))
	if err != nil || fence == nil {
		slog.Warn("herdr recovery could not read the host fence", "host", host, "error", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	report := svc.Recover(ctx, *fence, ports.SessionID(session), &r.guard)
	if report == nil {
		return
	}
	svc.Publish(ctx, *report)
}
