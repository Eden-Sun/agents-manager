package start

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LauncherExtras interface {
	AgentName(projectLabel, botID string) string
	PrepareRestrictedBot(ctx context.Context, bot db.Bot, host string) (*string, error)
	PaneEnv(ctx context.Context, bot db.Bot, host, runID, agent string, shimDir *string, fence *ports.HostFence) (map[string]string, error)
	CageEnvironment(ctx context.Context, env map[string]any, bot db.Bot, host string) error
	StartupDigest(ctx context.Context, projectID, botID string) (string, bool, error)
	InstallRestrictedPrompt(ctx context.Context, bot db.Bot, host, workspace string, env map[string]any) (string, error)
	RestrictedLaunchArgs(env map[string]any, promptPath string) []string
	OverlayFor(ctx context.Context, bot db.Bot) (RuntimeOverlay, error)
	ModelsList(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
}

type SetupLauncherDeps struct {
	setup.Deps
	Extras LauncherExtras
}

type defaultIdentityModels struct{ l LauncherExtras }

func (m defaultIdentityModels) ModelsList(ctx context.Context, host, kind string) (map[string]any, error) {
	return m.l.ModelsList(ctx, host, kind, nil, false)
}

func (d SetupLauncherDeps) AgentName(label, botID string) string {
	return d.Extras.AgentName(label, botID)
}

func (d SetupLauncherDeps) PrepareRestrictedBot(ctx context.Context, bot db.Bot, host string) (*string, error) {
	return d.Extras.PrepareRestrictedBot(ctx, bot, host)
}

func (d SetupLauncherDeps) PaneEnv(ctx context.Context, bot db.Bot, host, runID, agent string, shimDir *string, fence *ports.HostFence) (map[string]string, error) {
	return d.Extras.PaneEnv(ctx, bot, host, runID, agent, shimDir, fence)
}

func (d SetupLauncherDeps) CageEnvironment(ctx context.Context, env map[string]any, bot db.Bot, host string) error {
	return d.Extras.CageEnvironment(ctx, env, bot, host)
}

func (d SetupLauncherDeps) StartupDigest(ctx context.Context, projectID, botID string) (string, bool, error) {
	return d.Extras.StartupDigest(ctx, projectID, botID)
}

func (d SetupLauncherDeps) InstallRestrictedPrompt(ctx context.Context, bot db.Bot, host, workspace string, env map[string]any) (string, error) {
	return d.Extras.InstallRestrictedPrompt(ctx, bot, host, workspace, env)
}

func (d SetupLauncherDeps) RestrictedLaunchArgs(env map[string]any, promptPath string) []string {
	return d.Extras.RestrictedLaunchArgs(env, promptPath)
}

func (d SetupLauncherDeps) OverlayFor(ctx context.Context, bot db.Bot) (RuntimeOverlay, error) {
	return d.Extras.OverlayFor(ctx, bot)
}

func (d SetupLauncherDeps) ModelsList(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	return d.Extras.ModelsList(ctx, host, kind, identity, refresh)
}

func (d SetupLauncherDeps) EffortChecked(ctx context.Context, bot db.Bot, host string) db.Bot {
	return setup.EffortChecked(ctx, defaultIdentityModels{d.Extras}, bot, host)
}

func (d SetupLauncherDeps) MuseArgsRefusal(bot db.Bot, host string, extraArgs []string) string {
	if bot.Kind != muse.Kind || d.PlanFor == nil {
		return ""
	}
	plan, ok := d.PlanFor(host, bot.Kind, bot.Identity)
	if !ok {
		return ""
	}
	configured := ""
	if bot.Model != nil {
		configured = *bot.Model
	}
	return muse.ArgsOverrideRefusal(plan, configured, extraArgs)
}
