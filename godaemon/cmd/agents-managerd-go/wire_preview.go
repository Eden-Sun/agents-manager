package main

import (
	"context"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	apipreview "github.com/Eden-Sun/agents-manager/godaemon/internal/api/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

const previewManagementSession = "agents-manager"

type previewWiring struct {
	sources  previewSources
	envs     preview.LiveEnvs
	settings preview.LiveSettings
	events   preview.LiveEvents
	tunnels  preview.TunnelOps
	proxy    *preview.Proxy
	service  *preview.Service
}

type previewSources struct {
	access  preview.ExternalAccess
	lan     preview.LanSwitch
	tunnels preview.TunnelOps
	probe   preview.LocalProbe
	cfg     func(context.Context) preview.PreviewCfg
}

func (c *core) previewCfg(ctx context.Context) preview.PreviewCfg {
	if c.preview.sources.cfg != nil {
		return c.preview.sources.cfg(ctx)
	}
	return preview.PreviewCfg{}
}

type shutdownCtx struct{ done <-chan struct{} }

func (shutdownCtx) Deadline() (deadline time.Time, ok bool) { return time.Time{}, false }
func (s shutdownCtx) Done() <-chan struct{}                 { return s.done }
func (shutdownCtx) Value(any) any                           { return nil }
func (s shutdownCtx) Err() error {
	select {
	case <-s.done:
		return context.Canceled
	default:
		return nil
	}
}

type previewAccess struct{ c *core }

func (a previewAccess) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		access := a.c.preview.sources.access
		if access == nil {
			apierr.JSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "not_wired"})
			return
		}
		access.Guard(next).ServeHTTP(w, r)
	})
}

func (a previewAccess) Lease(r *http.Request) <-chan struct{} {
	access := a.c.preview.sources.access
	if access == nil {
		return nil
	}
	return access.Lease(r)
}

func (a previewAccess) Enabled() bool {
	lan := a.c.preview.sources.lan
	return lan != nil && lan.Enabled()
}

type previewTunnels struct {
	c      *core
	sealed bool
}

func (t previewTunnels) Open(ctx context.Context, host string, remote uint16) (uint16, uint64, error) {
	if t.sealed {
		return 0, 0, t.c.deny.refuse("preview SSH forward")
	}
	ops := t.c.preview.sources.tunnels
	if ops == nil {
		return 0, 0, errShareSeam
	}
	return ops.Open(ctx, host, remote)
}

func (t previewTunnels) Close(ctx context.Context, host string, local, remote uint16) {
	if t.sealed {
		return
	}
	if ops := t.c.preview.sources.tunnels; ops != nil {
		ops.Close(ctx, host, local, remote)
	}
}

func (t previewTunnels) Generation(ctx context.Context, host string) (uint64, bool) {
	ops := t.c.preview.sources.tunnels
	if ops == nil {
		return 0, false
	}
	return ops.Generation(ctx, host)
}

type previewProbe struct{ c *core }

func (p previewProbe) Dump(ctx context.Context) (string, bool) {
	if probe := p.c.preview.sources.probe; probe != nil {
		return probe.Dump(ctx)
	}
	return "", false
}

func (p previewProbe) Listen(ctx context.Context, pids []int32) (string, bool) {
	if probe := p.c.preview.sources.probe; probe != nil {
		return probe.Listen(ctx, pids)
	}
	return "", false
}

func (p previewProbe) Cwds(ctx context.Context, pids []int32) (string, bool) {
	if probe := p.c.preview.sources.probe; probe != nil {
		return probe.Cwds(ctx, pids)
	}
	return "", false
}

func (p previewProbe) Commands(ctx context.Context) (string, bool) {
	if probe := p.c.preview.sources.probe; probe != nil {
		return probe.Commands(ctx)
	}
	return "", false
}

type previewSessions struct{ c *core }

func (s previewSessions) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if s.c.rt.HostRuntime == nil {
		return nil, errShareSeam
	}
	return s.c.rt.HostRuntime.CurrentFence(ctx, host)
}

func (s previewSessions) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	if s.c.rt.HostRuntime == nil {
		return nil, errShareSeam
	}
	return s.c.rt.HostRuntime.SessionForBot(ctx, bot, host)
}

func (s previewSessions) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	if s.c.rt.HostRuntime == nil {
		return nil, errShareSeam
	}
	return s.c.rt.HostRuntime.SessionForRun(ctx, run)
}

func (s previewSessions) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	if s.c.rt.HostRuntime == nil {
		return false, errShareSeam
	}
	return s.c.rt.HostRuntime.IsConnected(ctx, fence, session)
}

type previewHosts struct {
	previewSessions
	shareLinks
}

type previewHerdr struct{ c *core }

func (h previewHerdr) PaneGet(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) (*ports.HerdrPaneInfo, error) {
	return h.c.rt.HerdrPort.PaneGet(ctx, f, s, id)
}

func (h previewHerdr) PaneRead(ctx context.Context, f ports.HostFence, s ports.SessionID, id string, src ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	return h.c.rt.HerdrPort.PaneRead(ctx, f, s, id, src, lines)
}

func (h previewHerdr) PaneShell(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) (ports.HerdrPaneShell, error) {
	return h.c.rt.HerdrPort.PaneShell(ctx, f, s, id)
}

func (h previewHerdr) PaneSendText(ctx context.Context, f ports.HostFence, s ports.SessionID, id, text string) error {
	return h.c.rt.HerdrPort.PaneSendText(ctx, f, s, id, text)
}

func (h previewHerdr) PaneSendKeys(ctx context.Context, f ports.HostFence, s ports.SessionID, id string, keys []string) error {
	return h.c.rt.HerdrPort.PaneSendKeys(ctx, f, s, id, keys)
}

func (h previewHerdr) PaneClose(ctx context.Context, f ports.HostFence, s ports.SessionID, id string) error {
	return h.c.rt.HerdrPort.PaneClose(ctx, f, s, id)
}

func (h previewHerdr) PaneSplit(ctx context.Context, f ports.HostFence, s ports.SessionID, target, direction, cwd string, env map[string]string) (ports.HerdrPaneInfo, error) {
	return h.c.rt.HerdrPort.PaneSplit(ctx, f, s, target, direction, cwd, env)
}

func (h previewHerdr) TabList(ctx context.Context, f ports.HostFence, s ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error) {
	return h.c.rt.HerdrPort.TabList(ctx, f, s, workspaceID)
}

func (h previewHerdr) TabClose(ctx context.Context, f ports.HostFence, s ports.SessionID, tabID string) (bool, error) {
	return h.c.rt.HerdrPort.TabClose(ctx, f, s, tabID)
}

func (c *core) previewTicketMissing() string {
	src := c.preview.sources
	switch {
	case src.access == nil:
		return "external access"
	case src.tunnels == nil:
		return "preview tunnels"
	case src.cfg == nil:
		return "preview settings"
	case c.rt.HostRuntime == nil:
		return "host runtime"
	case src.probe == nil:
		return "process probe"
	}
	return ""
}

func wirePreview(c *core) error {
	hosts := previewHosts{previewSessions{c}, shareLinks{c}}
	envs := preview.LiveEnvs{
		Herdr:      previewHerdr{c},
		Sessions:   previewSessions{c},
		Probe:      previewProbe{c},
		Exec:       shareExec{c},
		Hosts:      hosts,
		Management: previewManagementSession,
	}
	settings := preview.LiveSettings{Access: previewAccess{c}, Cfg: c.previewCfg}
	events := preview.LiveEvents{Sink: &eventbus.Sink{Bus: c.bus}}
	tunnels := previewTunnels{c: c, sealed: c.rt.Mode != ports.ModeLive}
	proxy, err := preview.NewProxy(tunnels, previewAccess{c})
	if err != nil {
		return err
	}
	svc, err := preview.New(preview.Deps{
		Store:    c.store,
		Envs:     envs,
		Proxy:    proxy,
		Events:   events,
		Settings: settings,
		Lifetime: shutdownCtx{done: c.state.Shutdown()},
	})
	if err != nil {
		return err
	}
	svc.EnableRemoteAttach()
	c.preview = previewWiring{sources: c.preview.sources, envs: envs, settings: settings, events: events, tunnels: tunnels, proxy: proxy, service: svc}
	assembled := &apipreview.Assembled{Proxy: proxy, Service: svc, Missing: c.previewTicketMissing}
	apipreview.Install(assembled)
	c.onShutdown = append(c.onShutdown, func() { apipreview.Reset(assembled) })
	c.recover = append(c.recover, step{order: 180, name: "preview reconcile_all", run: func(ctx context.Context) error {
		svc.ReconcileAll(ctx)
		return nil
	}})
	c.loops = append(c.loops, loop{name: "preview-watcher", run: func(ctx context.Context) {
		<-ctx.Done()
		svc.Wait()
	}})
	return nil
}
