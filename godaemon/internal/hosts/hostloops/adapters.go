package hostloops

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type MgrHosts struct {
	Mgr   *mgr.Manager
	Auth  *hostauth.Manager
	Local func() bool
}

func (h MgrHosts) Names() []string { return h.Auth.Names() }

func (h MgrHosts) Fence(ctx context.Context, host string) (*ports.HostFence, error) {
	return h.Auth.Fence(ctx, host)
}

func (h MgrHosts) Connected(host string) bool {
	if host == hosts.LocalHost {
		return h.Local()
	}
	st, ok := h.Mgr.StatusOf(host)
	return ok && st.Connected
}

type ToolsDetector struct{ Deps tools.Deps }

func (d ToolsDetector) Detect(ctx context.Context, host string, fence ports.HostFence) (string, error) {
	got, err := tools.Detect(ctx, d.Deps, host, fence)
	return got.Tools.CheckedAt, err
}

type ToolsAliases struct {
	Cache *tools.Cache
	Auth  ports.HostAuthority
	Exec  ports.HostExecPort
}

func (a ToolsAliases) Cached(host string) ([]tools.Identity, bool) {
	return a.Cache.ShellIdentities(host)
}

func (a ToolsAliases) Poll(ctx context.Context, _ string, fence ports.HostFence) ([]tools.Identity, bool) {
	return a.Cache.PollAliases(ctx, a.Auth, a.Exec, fence)
}

type MgrVersions struct {
	Mgr   *mgr.Manager
	Exec  ports.HostExecPort
	Cache mgr.ToolCache
}

func (v MgrVersions) offline(host string) bool {
	if host == hosts.LocalHost {
		return v.Exec.PortMode() == ports.ModeReplay
	}
	return v.Mgr.Replay()
}

func (v MgrVersions) ProbeCLI(ctx context.Context, host string, fence ports.HostFence) *string {
	if v.offline(host) {
		return nil
	}
	return tools.ProbeHerdrCLI(ctx, v.Exec, fence)
}

func (v MgrVersions) Refresh(ctx context.Context, host string, fence ports.HostFence, cli *string) bool {
	if v.offline(host) {
		return false
	}
	return v.Mgr.RefreshVersion(ctx, host, fence, cli, v.Cache)
}

var (
	_ mgr.Hooks     = (*Hooks)(nil)
	_ DetectHooks   = (*Hooks)(nil)
	_ mgr.ToolCache = (*tools.Cache)(nil)
	_ Hosts         = MgrHosts{}
	_ Detector      = ToolsDetector{}
	_ Aliases       = ToolsAliases{}
	_ Versions      = MgrVersions{}
)
