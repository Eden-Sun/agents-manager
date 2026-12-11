package turnenv

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/preflight"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

var ErrNotReady = errors.New("api bot turn environment is missing a dependency")

type RemoteHost struct {
	Fence      ports.HostFence
	RemotePath string
	Connected  func() bool
}

func (RemoteHost) String() string { return "RemoteHost(<ports>)" }

func (RemoteHost) GoString() string { return "turnenv.RemoteHost(<ports>)" }

func (RemoteHost) LogValue() slog.Value { return slog.StringValue("RemoteHost(<ports>)") }

type Deps struct {
	Config        func(ctx context.Context) (config.Config, error)
	ReadKey       func(ctx context.Context, path string) (string, error)
	AgentMD       func(ctx context.Context, project db.Project) (string, error)
	Attachment    func(ctx context.Context, id string) (mime string, data []byte, err error)
	SandboxReady  func() bool
	Sandbox       ports.SandboxExecPort
	Exec          ports.HostExecPort
	Remote        func(ctx context.Context, host string) (RemoteHost, bool)
	BotWebDefault func(cfg config.Config, bot db.Bot) (search, fetch bool)
}

func (Deps) String() string { return "Deps(<ports>)" }

func (Deps) GoString() string { return "turnenv.Deps(<ports>)" }

func (Deps) LogValue() slog.Value { return slog.StringValue("Deps(<ports>)") }

type Env struct {
	d Deps
}

func (Env) String() string { return "Env(<ports>)" }

func (Env) GoString() string { return "turnenv.Env(<ports>)" }

func (Env) LogValue() slog.Value { return slog.StringValue("Env(<ports>)") }

var _ runtime.TurnEnv = (*Env)(nil)

func New(d Deps) (*Env, error) {
	if d.Config == nil || d.ReadKey == nil || d.AgentMD == nil || d.Attachment == nil || d.SandboxReady == nil ||
		d.Sandbox == nil || d.Exec == nil || d.Remote == nil || d.BotWebDefault == nil {
		return nil, ErrNotReady
	}
	return &Env{d: d}, nil
}

func validated(cfg config.Config, openai bool) (*config.APIBotLimits, error) {
	if openai {
		return cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
	}
	return cfg.ClaudeAPI.APIBot.Validated(cfg.ClaudeAPI.Enabled)
}

func (e *Env) Limits(ctx context.Context, openai bool) (*runtime.TurnLimits, string) {
	cfg, err := e.d.Config(ctx)
	if err != nil {
		return nil, "api_bot_config_invalid"
	}
	limits, err := validated(cfg, openai)
	switch {
	case err != nil:
		return nil, "api_bot_config_invalid"
	case limits == nil && openai:
		return nil, "openai_not_configured"
	case limits == nil:
		return nil, "api_bot_disabled"
	}
	out := &runtime.TurnLimits{
		MaxAPICallsPerTurn:              limits.MaxAPICallsPerTurn,
		MaxRequestsPerHour:              limits.MaxRequestsPerHour,
		TurnTimeoutSecs:                 limits.TurnTimeoutSecs,
		MaxOutputTokens:                 limits.MaxOutputTokens,
		MaxCheckpointBytes:              int(limits.MaxCheckpointBytes),
		CommandTimeoutSecs:              limits.CommandTimeoutSecs,
		MaxToolOutputBytes:              int(limits.MaxToolOutputBytes),
		MaxTurnCostMicrousd:             limits.MaxTurnCostMicrousd,
		CompactAtInputTokens:            limits.CompactAtInputTokens,
		ClearToolUsesAtInputTokens:      limits.ClearToolUsesAtInputTokens,
		ClearToolUsesKeep:               limits.ClearToolUsesKeep,
		ClearToolUsesClearAtLeast:       limits.ClearToolUsesClearAtLeast,
		AutoLowerEffortTurnCostMicrousd: limits.AutoLowerEffortTurnCostMicrousd,
	}
	if openai {
		out.TotalCapUSD, out.TotalCapSince = cfg.OpenAIAPI.APIBot.TotalCapUSD, cfg.OpenAIAPI.APIBot.TotalCapSince
	} else {
		out.TotalCapUSD, out.TotalCapSince = cfg.ClaudeAPI.APIBot.TotalCapUSD, cfg.ClaudeAPI.APIBot.TotalCapSince
	}
	return out, ""
}

func (e *Env) Tools(ctx context.Context, bot db.Bot, project db.Project, limits runtime.TurnLimits) (runner.Tools, error) {
	root := preflight.BotCwd(bot, project)
	tl := tools.Limits{Timeout: time.Duration(limits.CommandTimeoutSecs) * time.Second, OutputBytes: limits.MaxToolOutputBytes}
	if project.Host == localHost {
		if !e.d.SandboxReady() {
			return nil, errors.New("bash isolation unavailable")
		}
		local, err := tools.NewLocal(tools.LocalConfig{Root: root, Limits: tl, Sandbox: e.d.Sandbox})
		if err != nil {
			return nil, err
		}
		return &toolSet{run: local.Execute, close: local.Close}, nil
	}
	host, ok := e.d.Remote(ctx, project.Host)
	if !ok || host.Connected == nil {
		return nil, errors.New("host is not registered")
	}
	remote, err := tools.NewRemote(tools.RemoteConfig{
		Host: project.Host, Fence: host.Fence, Root: root, RemotePath: host.RemotePath,
		Limits: tl, Exec: e.d.Exec, Connected: host.Connected,
	})
	if err != nil {
		return nil, err
	}
	return &toolSet{run: remote.Execute}, nil
}

func (e *Env) KeySource(openai bool) runner.KeySource {
	snapshot := func(ctx context.Context) (*config.APIBotLimits, string) {
		cfg, err := e.d.Config(ctx)
		if err != nil {
			return nil, ""
		}
		limits, err := validated(cfg, openai)
		if err != nil {
			return nil, ""
		}
		if openai {
			return limits, cfg.OpenAIAPI.KeyFile
		}
		return limits, cfg.ClaudeAPI.KeyFile
	}
	return runtime.ConfigKeySource{
		Valid:   func(ctx context.Context) bool { limits, _ := snapshot(ctx); return limits != nil },
		KeyFile: func(ctx context.Context) string { _, path := snapshot(ctx); return path },
		Read:    e.d.ReadKey,
	}
}

func (e *Env) AgentMD(ctx context.Context, project db.Project) (string, error) {
	return e.d.AgentMD(ctx, project)
}

func (e *Env) ConfigWebTools(ctx context.Context, bot db.Bot) (bool, bool) {
	cfg, err := e.d.Config(ctx)
	if err != nil {
		return false, false
	}
	return e.d.BotWebDefault(cfg, bot)
}

func (e *Env) ReadAttachment(ctx context.Context, id string) (string, []byte, error) {
	return e.d.Attachment(ctx, id)
}

type toolSet struct {
	run   func(ctx context.Context, call tools.Call) (string, error)
	close func() error
	once  sync.Once
	err   error
}

func (t *toolSet) Close() error {
	t.once.Do(func() {
		if t.close != nil {
			t.err = t.close()
		}
	})
	return t.err
}

func (t *toolSet) Execute(ctx context.Context, call core.ToolCall) (string, bool) {
	input, _ := call.Input.(map[string]any)
	out, err := t.run(ctx, tools.Call{Name: call.Name, Input: input})
	if err != nil {
		return err.Error(), false
	}
	return out, true
}
