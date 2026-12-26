package runwire

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimeoverlay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type LauncherSources struct {
	Share         func() admin.PrepareDeps
	Identities    func(ctx context.Context, host string) ([]tools.Identity, error)
	Models        func(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
	StartupDigest func(ctx context.Context, projectID, botID string) (string, bool, error)
	CallEnv       func(bot db.Bot, host string) map[string]string
}

func (r *Run) StartLauncher(src *LauncherSources) start.Launcher {
	return start.ServiceLauncher{S: r.Start, Deps: start.SetupLauncherDeps{Deps: r.Setup, Extras: launcherExtras{r: r, src: src}}, CallEnv: src.CallEnv}
}

type launcherExtras struct {
	r   *Run
	src *LauncherSources
}

var _ start.LauncherExtras = launcherExtras{}

func (launcherExtras) AgentName(projectLabel, botID string) string {
	return reconcile.AgentName(projectLabel, botID)
}

func (x launcherExtras) identities(ctx context.Context, bot db.Bot, host string) ([]tools.Identity, *tools.Identity, error) {
	if x.src.Identities == nil {
		return nil, nil, notWired("launcher 的身份清單")
	}
	list, err := x.src.Identities(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	if bot.Identity == nil || strings.TrimSpace(*bot.Identity) == "" {
		return list, nil, nil
	}
	id, ok := tools.IdentityForHost(list, *bot.Identity)
	if !ok {
		return nil, nil, errors.New("身份 `" + *bot.Identity + "` 在主機 " + host + " 讀不到，不啟動（不會退回這台機器的預設帳號）")
	}
	return list, &id, nil
}

func (x launcherExtras) hostAt(ctx context.Context, host string, fence *ports.HostFence) (setup.Host, error) {
	if fence != nil && fence.HostID != host {
		return setup.Host{}, errors.New("host fence `" + fence.HostID + "` does not match `" + host + "`")
	}
	h, ok := x.r.Setup.Hosts.Lookup(ctx, host)
	if fence == nil {
		if !ok {
			return setup.Host{}, errors.New("unknown host `" + host + "`")
		}
		return h, nil
	}
	if !ok || h.Fence.Generation != fence.Generation {
		return setup.Host{}, errors.New("host `" + host + "` changed while resolving HOME")
	}
	h.Fence = *fence
	return h, nil
}

func (x launcherExtras) PaneEnv(ctx context.Context, bot db.Bot, host, runID, agent string, shimDir *string, fence *ports.HostFence) (map[string]string, error) {
	h, err := x.hostAt(ctx, host, fence)
	if err != nil {
		return nil, err
	}
	list, _, err := x.identities(ctx, bot, host)
	if err != nil {
		return nil, err
	}
	d := x.r.Setup
	d.Identities = func(context.Context, string) []tools.Identity { return list }
	return d.PaneEnvForFence(ctx, bot, host, runID, agent, shimDir, h)
}

func (x launcherExtras) OverlayFor(ctx context.Context, bot db.Bot) (start.RuntimeOverlay, error) {
	o, err := runtimeoverlay.For(ctx, x.r.Setup.DB, bot)
	if err != nil {
		return start.RuntimeOverlay{}, err
	}
	rev, err := runtimeoverlay.PolicyRevOf(o.Eff, o.Turbo)
	if err != nil {
		return start.RuntimeOverlay{}, err
	}
	return start.RuntimeOverlay{Model: o.Model, Effort: o.Effort, Env: o.Env, Args: o.Args, PolicyRev: rev}, nil
}

func (x launcherExtras) StartupDigest(ctx context.Context, projectID, botID string) (string, bool, error) {
	if x.src.StartupDigest == nil {
		slog.Warn("ledger startup digest is not wired; starting without it", "bot", botID, "project", projectID)
		return "", false, nil
	}
	return x.src.StartupDigest(ctx, projectID, botID)
}
