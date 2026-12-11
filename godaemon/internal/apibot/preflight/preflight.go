package preflight

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localHost = "local"

	reasonDisabled             = "api_bot_disabled"
	reasonCapMissing           = "api_bot_turn_cost_cap_missing"
	reasonConfigInvalid        = "api_bot_config_invalid"
	reasonOpenAINotConfigured  = "openai_not_configured"
	reasonWorkspaceUnavailable = "api_bot_workspace_unavailable"
	reasonKeyUnavailable       = "api_bot_key_unavailable"
)

var ErrNotReady = errors.New("api bot preflight is missing a dependency")

var snapshotKey = func(ctx context.Context, source runner.KeySource) (*runner.Secret, error) {
	return source.Snapshot(ctx)
}

type Hosts interface {
	Lookup(ctx context.Context, host string) (known, connected bool)
}

type Sandbox interface {
	SandboxInstalled() bool
	SandboxUserNamespace(ctx context.Context) bool
}

type Deps struct {
	Config  func(ctx context.Context) (config.Config, error)
	ReadKey func(ctx context.Context, path string) (string, error)
	Files   ports.LocalFS
	Hosts   Hosts
	Sandbox Sandbox
}

func (Deps) String() string { return "Deps(<ports>)" }

func (Deps) GoString() string { return "preflight.Deps(<ports>)" }

func (Deps) LogValue() slog.Value { return slog.StringValue("Deps(<ports>)") }

type Preflight struct {
	d Deps
}

func (Preflight) String() string { return "Preflight(<ports>)" }

func (Preflight) GoString() string { return "preflight.Preflight(<ports>)" }

func (Preflight) LogValue() slog.Value { return slog.StringValue("Preflight(<ports>)") }

var _ runtime.StartPreflight = (*Preflight)(nil)

func New(d Deps) (*Preflight, error) {
	if d.Config == nil || d.ReadKey == nil || d.Files == nil || d.Hosts == nil || d.Sandbox == nil {
		return nil, ErrNotReady
	}
	return &Preflight{d: d}, nil
}

func (p *Preflight) HostConnected(ctx context.Context, host string) bool {
	_, connected := p.d.Hosts.Lookup(ctx, host)
	return connected
}

func (p *Preflight) Limits(ctx context.Context, bot db.Bot) (runtime.StartLimits, string) {
	cfg, err := p.d.Config(ctx)
	if err != nil {
		slog.Warn("api native start refused: config unreadable", "bot", bot.ID)
		return runtime.StartLimits{}, reasonConfigInvalid
	}
	limits, reason := p.limits(ctx, cfg, bot.Kind)
	if reason != "" {
		return runtime.StartLimits{}, reason
	}
	return runtime.StartLimits{MaxOutputTokens: int64(limits.MaxOutputTokens), MaxTurnCostMicrousd: limits.MaxTurnCostMicrousd}, ""
}

func (p *Preflight) limits(ctx context.Context, cfg config.Config, kind string) (*config.APIBotLimits, string) {
	if kind == kinds.OpenAIAPI {
		status := func(path string) error {
			_, err := p.d.ReadKey(ctx, path)
			return err
		}
		if openai.Configured(cfg.OpenAIAPI, status) != nil {
			return nil, reasonOpenAINotConfigured
		}
		limits, err := cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
		switch {
		case err != nil:
			return nil, reasonConfigInvalid
		case limits == nil:
			return nil, reasonOpenAINotConfigured
		}
		return limits, ""
	}
	if !cfg.ClaudeAPI.Enabled || !cfg.ClaudeAPI.APIBot.Enabled {
		return nil, reasonDisabled
	}
	if limit := cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd; limit == nil || *limit == 0 {
		return nil, reasonCapMissing
	}
	limits, err := cfg.ClaudeAPI.APIBot.Validated(cfg.ClaudeAPI.Enabled)
	switch {
	case err != nil:
		return nil, reasonConfigInvalid
	case limits == nil:
		return nil, reasonDisabled
	}
	return limits, ""
}

func (p *Preflight) SandboxAvailable(ctx context.Context) bool {
	return p.d.Sandbox.SandboxInstalled() && p.d.Sandbox.SandboxUserNamespace(ctx)
}

func (p *Preflight) KeyReady(ctx context.Context, bot db.Bot, project db.Project, _ runtime.StartLimits) string {
	limits, keyFile := p.keyConfig(ctx, bot.Kind)
	if !p.workspaceReady(ctx, bot, project, limits) {
		return reasonWorkspaceUnavailable
	}
	source := runtime.ConfigKeySource{
		Valid:   func(context.Context) bool { return limits != nil },
		KeyFile: func(context.Context) string { return keyFile },
		Read:    p.d.ReadKey,
	}
	secret, err := snapshotKey(ctx, source)
	if err != nil {
		return reasonKeyUnavailable
	}
	defer secret.Zero()
	if secret.IsEmpty() {
		return reasonKeyUnavailable
	}
	return ""
}

func (p *Preflight) keyConfig(ctx context.Context, kind string) (*config.APIBotLimits, string) {
	cfg, err := p.d.Config(ctx)
	if err != nil {
		return nil, ""
	}
	if kind == kinds.OpenAIAPI {
		limits, err := cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
		if err != nil {
			return nil, ""
		}
		return limits, cfg.OpenAIAPI.KeyFile
	}
	limits, err := cfg.ClaudeAPI.APIBot.Validated(cfg.ClaudeAPI.Enabled)
	if err != nil {
		return nil, ""
	}
	return limits, cfg.ClaudeAPI.KeyFile
}

func (p *Preflight) workspaceReady(ctx context.Context, bot db.Bot, project db.Project, limits *config.APIBotLimits) bool {
	if limits != nil {
		tl := tools.Limits{Timeout: time.Duration(limits.CommandTimeoutSecs) * time.Second, OutputBytes: int(limits.MaxToolOutputBytes)}
		if tl.Validate() != nil {
			return false
		}
	}
	root := BotCwd(bot, project)
	if project.Host != localHost {
		if known, _ := p.d.Hosts.Lookup(ctx, project.Host); !known {
			return false
		}
		return tools.CheckRemoteRoot(root) == nil
	}
	if !p.d.Sandbox.SandboxInstalled() {
		return false
	}
	real, err := p.d.Files.Canonicalize(ctx, root)
	if err != nil {
		return false
	}
	info, err := p.d.Files.Stat(ctx, real)
	return err == nil && info.IsDir()
}

func BotCwd(bot db.Bot, project db.Project) string {
	if bot.Cwd != nil {
		if cwd := strings.TrimSpace(*bot.Cwd); cwd != "" {
			return cwd
		}
	}
	return project.Path
}
