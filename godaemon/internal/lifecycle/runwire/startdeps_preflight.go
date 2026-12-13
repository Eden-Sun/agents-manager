package runwire

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudesessionwatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

type LaunchPreflight struct {
	Run            *Run
	Trust          *trust.Service
	HostIdentities func(ctx context.Context, host string) ([]tools.Identity, error)
}

var _ start.Preflight = LaunchPreflight{}

func (p LaunchPreflight) KindInstalled(ctx context.Context, host, kind string) error {
	probe := p.Run.Base.RT.KindProbe
	if probe == nil {
		return notWired("KindProbe")
	}
	return start.EnsureKindInstalled(ctx, probe, host, kind)
}

func (p LaunchPreflight) exec(ctx context.Context, host, script string) (string, error) {
	b := p.Run.Base
	fence, err := b.Auth.CurrentFence(ctx, host)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("unknown host `%s`", host)
	}
	var res ports.ExecResult
	current, err := b.Auth.RunIfCurrent(ctx, *fence, func(ctx context.Context) (err error) {
		res, err = b.RT.HostExec.Exec(ports.WithExecBudget(ctx, claudesessionwatch.ExecTimeout), *fence, script, nil)
		return err
	})
	if err != nil {
		return "", err
	}
	if !current {
		return "", fmt.Errorf("host `%s` changed while checking its claude hooks", host)
	}
	return res.Stdout + res.Stderr, nil
}

func (p LaunchPreflight) claudeIdentities(ctx context.Context, host string) []string {
	list, err := p.HostIdentities(ctx, host)
	if err != nil {
		slog.Warn("claude identities unreadable", "host", host, "error", err)
		return nil
	}
	var out []string
	for _, i := range list {
		if kinds.Harness(i.Kind) == "claude" {
			out = append(out, i.Name)
		}
	}
	return out
}

func (p LaunchPreflight) ClaudeHookWarning(ctx context.Context, bot db.Bot, host string) *string {
	if kinds.Harness(bot.Kind) != "claude" {
		return nil
	}
	probe := claudesessionwatch.Real{
		Exec:             p.exec,
		ClaudeIdentities: p.claudeIdentities,
		ConfigDir: func(ctx context.Context, host, identity string) (string, error) {
			return p.Run.Start.IdentityConfigDir(ctx, host, optional(identity))
		},
	}
	if why, warn := claudesessionwatch.Preflight(ctx, probe, host, bot.Identity); warn {
		return &why
	}
	return nil
}

func (p LaunchPreflight) Pretrust(ctx context.Context, bot db.Bot, host, dir string) []string {
	return p.Trust.ForStart(ctx, bot, host, dir)
}

func (p LaunchPreflight) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	return p.Run.Base.refuseHandedOff(ctx, bot)
}

func (p LaunchPreflight) ExpertHostGate(host string) sync.Locker { return p.Run.Base.expertGate(host) }

func (LaunchPreflight) LaunchRev(bot db.Bot) string { return launchrev.Of(bot) }
