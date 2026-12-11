package hostloops

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostEvents interface {
	IsSharedHost(ctx context.Context, host string) bool
	HostChanged(ctx context.Context, fence ports.HostFence)
	BaselineDetected(ctx context.Context, host string, fence ports.HostFence, checkedAt string)
	ForgetHostObservations(ctx context.Context, host string)
	HostRemoved(ctx context.Context, host string)
}

type AfterConnect interface {
	Reconcile(ctx context.Context, host string) error
	RearmRelay(ctx context.Context, host string)
	BeforeDetect(ctx context.Context, host string)
	BeforeTighten(ctx context.Context, host string)
	AfterTighten(ctx context.Context, host string)
	WaitStartupReady(ctx context.Context) error
	Autostart(ctx context.Context, host string, reconciled bool)
}

type Hooks struct {
	events HostEvents
	after  AfterConnect
	loops  *Set
	local  atomic.Bool
}

func NewHooks(events HostEvents, after AfterConnect) (*Hooks, error) {
	if events == nil || after == nil {
		return nil, errors.New("hostloops: HostEvents and AfterConnect are required")
	}
	return &Hooks{events: events, after: after}, nil
}

func (h *Hooks) Attach(s *Set) { h.loops = s }

func (h *Hooks) LocalHerdrConnected() bool { return h.local.Load() }

func (h *Hooks) IsSharedHost(ctx context.Context, host string) bool {
	return h.events.IsSharedHost(ctx, host)
}

func (h *Hooks) HostChanged(ctx context.Context, fence ports.HostFence) {
	h.events.HostChanged(ctx, fence)
}

func (h *Hooks) BaselineDetected(ctx context.Context, host string, fence ports.HostFence, checkedAt string) {
	h.events.BaselineDetected(ctx, host, fence, checkedAt)
}

func (h *Hooks) ForgetHostObservations(ctx context.Context, host string) {
	h.events.ForgetHostObservations(ctx, host)
}

func (h *Hooks) HostRemoved(ctx context.Context, host string) {
	h.events.HostRemoved(ctx, host)
}

func (h *Hooks) SetLocalHerdrConnected(ok bool) { h.local.Store(ok) }

func (h *Hooks) HostConnected(ctx context.Context, host string) {
	reconciled := true
	if err := h.after.Reconcile(ctx, host); err != nil {
		slog.Error("reconcile after connect failed", "host", host, "error", err)
		reconciled = false
	}
	if reconciled {
		h.after.RearmRelay(ctx, host)
	}
	h.after.BeforeDetect(ctx, host)
	if h.loops != nil {
		h.loops.Detect(host)
	}
	h.after.BeforeTighten(ctx, host)
	if h.loops != nil {
		h.loops.TightenSoon(host)
	}
	h.after.AfterTighten(ctx, host)
	if h.after.WaitStartupReady(ctx) != nil || ctx.Err() != nil {
		return
	}
	h.after.Autostart(ctx, host, reconciled)
}
