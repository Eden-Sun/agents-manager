package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var hostConnGaps = map[string]string{
	"peers.Identities":    "W6 #2525：config store 的 identities；未接前偵測只看到空身份清單",
	"peers.Events":        "W6 #2525：hostwire.HostChanges（HostChanged／BaselineDetected／Forget／Removed／IsSharedHost）；未接前只記 warn",
	"peers.Reconcile":     "W1A #2518：連上後的 reconcile；未接前一律視為失敗，不 rearm relay、autostart 帶 unreconciled",
	"peers.RearmRelay":    "W1D #2529：relay-watch rearm",
	"peers.BeforeDetect":  "W8 #2526＋W1C #2520：events global 與 hookrecv replay",
	"peers.BeforeTighten": "W2 #2521：remote purge 與 shim refresh",
	"peers.AfterTighten":  "W2 #2521：remote guard",
	"peers.Autostart":     "W2 #2521：主機連上後的 autostart",
}

type hostConnPeers struct {
	Identities    func(ctx context.Context) []tools.Identity
	Events        func() hostloops.HostEvents
	Reconcile     func(ctx context.Context, host string) error
	RearmRelay    func(ctx context.Context, host string)
	BeforeDetect  func(ctx context.Context, host string)
	BeforeTighten func(ctx context.Context, host string)
	AfterTighten  func(ctx context.Context, host string)
	Autostart     func(ctx context.Context, host string, reconciled bool)
}

func (p *hostConnPeers) missing() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"peers.Identities", p.Identities != nil},
		{"peers.Events", p.Events != nil},
		{"peers.Reconcile", p.Reconcile != nil},
		{"peers.RearmRelay", p.RearmRelay != nil},
		{"peers.BeforeDetect", p.BeforeDetect != nil},
		{"peers.BeforeTighten", p.BeforeTighten != nil},
		{"peers.AfterTighten", p.AfterTighten != nil},
		{"peers.Autostart", p.Autostart != nil},
	} {
		if !f.set {
			out = append(out, f.name)
		}
	}
	return out
}

func unwired(what, host string) {
	slog.Warn("host hook not wired; skipped", "hook", what, "host", host)
}

type hostConnHooks struct {
	p *hostConnPeers
	c *core
}

func (h hostConnHooks) events() hostloops.HostEvents {
	if h.p.Events == nil {
		return nil
	}
	return h.p.Events()
}

func (h hostConnHooks) IsSharedHost(ctx context.Context, host string) bool {
	if ev := h.events(); ev != nil {
		return ev.IsSharedHost(ctx, host)
	}
	return false
}

func (h hostConnHooks) HostChanged(ctx context.Context, fence ports.HostFence) {
	if ev := h.events(); ev != nil {
		ev.HostChanged(ctx, fence)
		return
	}
	unwired("HostChanged", fence.HostID)
}

func (h hostConnHooks) BaselineDetected(ctx context.Context, host string, fence ports.HostFence, checkedAt string) {
	if ev := h.events(); ev != nil {
		ev.BaselineDetected(ctx, host, fence, checkedAt)
		return
	}
	unwired("BaselineDetected", host)
}

func (h hostConnHooks) ForgetHostObservations(ctx context.Context, host string) {
	if ev := h.events(); ev != nil {
		ev.ForgetHostObservations(ctx, host)
		return
	}
	unwired("ForgetHostObservations", host)
}

func (h hostConnHooks) HostRemoved(ctx context.Context, host string) {
	if ev := h.events(); ev != nil {
		ev.HostRemoved(ctx, host)
		return
	}
	unwired("HostRemoved", host)
}

var errReconcileUnwired = errors.New("reconcile after connect is not wired")

func (h hostConnHooks) Reconcile(ctx context.Context, host string) error {
	if h.p.Reconcile == nil {
		return errReconcileUnwired
	}
	return h.p.Reconcile(ctx, host)
}

func call(what string, fn func(context.Context, string), ctx context.Context, host string) {
	if fn == nil {
		unwired(what, host)
		return
	}
	fn(ctx, host)
}

func (h hostConnHooks) RearmRelay(ctx context.Context, host string) {
	call("RearmRelay", h.p.RearmRelay, ctx, host)
}

func (h hostConnHooks) BeforeDetect(ctx context.Context, host string) {
	call("BeforeDetect", h.p.BeforeDetect, ctx, host)
}

func (h hostConnHooks) BeforeTighten(ctx context.Context, host string) {
	call("BeforeTighten", h.p.BeforeTighten, ctx, host)
}

func (h hostConnHooks) AfterTighten(ctx context.Context, host string) {
	call("AfterTighten", h.p.AfterTighten, ctx, host)
}

func (h hostConnHooks) WaitStartupReady(ctx context.Context) error {
	return h.c.state.Startup.WaitReady(ctx)
}

func (h hostConnHooks) Autostart(ctx context.Context, host string, reconciled bool) {
	if h.p.Autostart == nil {
		unwired("Autostart", host)
		return
	}
	h.p.Autostart(ctx, host, reconciled)
}

type hostConns struct {
	peers *hostConnPeers
	hooks *hostloops.Hooks
	mgr   *mgr.Manager
	loops *hostloops.Set
}

func wireHostConns(c *core, auth *hostauth.Manager, cache *tools.Cache) (*hostConns, error) {
	peers := &hostConnPeers{}
	adapter := hostConnHooks{p: peers, c: c}
	hooks, err := hostloops.NewHooks(adapter, adapter)
	if err != nil {
		return nil, err
	}
	m, err := mgr.New(mgr.Config{Auth: auth, Exec: c.rt.HostExec, SSH: c.deny, Hooks: hooks})
	if err != nil {
		return nil, err
	}
	set, err := hostloops.New(hostloops.Deps{
		Hosts:       hostloops.MgrHosts{Mgr: m, Auth: auth, Local: hooks.LocalHerdrConnected},
		Detector:    hostloops.ToolsDetector{Deps: tools.Deps{Exec: c.rt.HostExec, Auth: auth, Cache: cache, Now: db.Now, Config: peers.identities}},
		DetectHooks: hooks,
		Aliases:     hostloops.ToolsAliases{Cache: cache, Exec: c.rt.HostExec},
		Versions:    hostloops.MgrVersions{Mgr: m, Exec: c.rt.HostExec, Cache: cache},
		Exec:        c.rt.HostExec,
	})
	if err != nil {
		return nil, err
	}
	hooks.Attach(set)
	c.loops = append(c.loops, loop{name: mgr.LoopName, run: m.Run})
	for _, l := range set.Loops() {
		c.loops = append(c.loops, loop{name: l.Name, run: l.Run})
	}
	return &hostConns{peers: peers, hooks: hooks, mgr: m, loops: set}, nil
}

func (p *hostConnPeers) identities(ctx context.Context) []tools.Identity {
	if p.Identities == nil {
		return nil
	}
	return p.Identities(ctx)
}

func (d *denyPort) StartMaster(_ context.Context, host string, _ []string) (ports.SSHMaster, error) {
	return nil, d.refuse("ssh master " + host)
}

func (d *denyPort) Control(context.Context, []string) ([]byte, error) {
	return nil, d.refuse("ssh control")
}
