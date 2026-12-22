package runtimeoverlay

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

const (
	autoCompactEnv    = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"
	agyAutoCompactEnv = "AGY_CLI_AUTO_COMPACT_OVERRIDE"
	longContext       = "[1m]"
	TurboRevSuffix    = ".turbo"
)

type Apply int

const (
	Off Apply = iota
	Explicit
	ClaudeDefault
)

type Overlay struct {
	Model *string
	Env   map[string]string
	Args  []string
	Eff   runtimepolicy.Effective

	Effort *string
	Turbo  turbo.Decision
}

func settings(raw string) *runtimepolicy.RuntimeSettings {
	s, err := runtimepolicy.Parse(raw)
	if err != nil {
		return nil
	}
	return &s
}

func roleSettings(bot db.Bot, rolePolicy map[string]any) *runtimepolicy.RuntimeSettings {
	if bot.Role == nil {
		return nil
	}
	v, ok := rolePolicy[*bot.Role]
	if !ok {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return settings(string(raw))
}

func Resolve(bot db.Bot, rolePolicy map[string]any, isShareBot bool) (runtimepolicy.Effective, Apply) {
	var ov *runtimepolicy.RuntimeSettings
	if bot.RuntimeOverrideJSON != nil {
		ov = settings(*bot.RuntimeOverrideJSON)
	}
	role := roleSettings(bot, rolePolicy)
	eff := runtimepolicy.Merge(ov, role)
	explicit := eff.ContextTokens != nil
	if !explicit && (isShareBot || kinds.Harness(bot.Kind) == "claude") {
		eff.ContextTokens = runtimepolicy.DefaultContextTokensFor(bot.Kind, isShareBot)
	}
	switch {
	case explicit || isShareBot:
		return eff, Explicit
	case kinds.Harness(bot.Kind) == "claude" && eff.ContextTokens != nil:
		return eff, ClaudeDefault
	}
	return eff, Off
}

func PolicyRevOf(eff runtimepolicy.Effective, decision turbo.Decision) (string, error) {
	canon, err := serdejson.MarshalString([]any{
		eff.ContextTokens, eff.KeepWarm, eff.KeepWarmAfterMin, eff.HotCompactAfterMin, eff.HotCompactMinPct, eff.WebSearch, eff.WebFetch,
	})
	if err != nil {
		return "", err
	}
	rev := fmt.Sprintf("%016x", launchrev.FNV1a64(canon))
	if decision.Applies {
		rev += TurboRevSuffix
	}
	return rev, nil
}

func launchParams(kind, model string, tokens uint32) (string, map[string]string, []string) {
	switch kinds.Harness(kind) {
	case "claude":
		if tokens > runtimepolicy.ClaudeBaseWindow && !strings.HasSuffix(model, longContext) {
			model += longContext
		}
		return model, map[string]string{autoCompactEnv: fmt.Sprint(tokens)}, nil
	case "codex":
		return model, nil, []string{"-c", fmt.Sprintf("model_auto_compact_token_limit=%d", tokens)}
	case "agy":
		return model, map[string]string{agyAutoCompactEnv: fmt.Sprint(tokens)}, nil
	}
	return model, nil, nil
}

func Build(bot db.Bot, eff runtimepolicy.Effective, apply Apply) Overlay {
	out := Overlay{Eff: eff}
	if eff.ContextTokens == nil || apply == Off {
		return out
	}
	ctx := *eff.ContextTokens
	if apply == ClaudeDefault {
		_, out.Env, _ = launchParams("claude", "", ctx)
		return out
	}
	model := ""
	if bot.Model != nil {
		model = *bot.Model
	}
	window := runtimepolicy.ContextWindow(bot.Kind)
	if window == 0 || ctx < runtimepolicy.ContextMin {
		slog.Warn("role policy context not applied: unsupported kind or too small", "bot", bot.Name, "kind", bot.Kind, "ctx", ctx)
		return out
	}
	if kinds.Harness(bot.Kind) == "claude" && ctx > runtimepolicy.ClaudeBaseWindow && model == "" {
		slog.Warn("role policy context above 200000 needs a model; not applied", "bot", bot.Name)
		return out
	}
	launched, env, args := launchParams(bot.Kind, model, min(ctx, window))
	out.Env, out.Args = env, args
	if launched != model {
		out.Model = &launched
	}
	return out
}

func load(ctx context.Context, q db.CoreConn, bot db.Bot) (map[string]any, error) {
	project, err := db.ProjectByID(ctx, q, bot.ProjectID)
	if err != nil || project == nil {
		return nil, err
	}
	v, err := serdejson.DecodeAny(project.RolePolicyJSON)
	if err != nil {
		return nil, nil
	}
	policy, _ := v.(map[string]any)
	return policy, nil
}

func For(ctx context.Context, q db.CoreConn, bot db.Bot) (Overlay, error) {
	policy, err := load(ctx, q, bot)
	if err != nil {
		return Overlay{}, err
	}
	isShare, err := db.IsShareBot(ctx, q, bot.ID)
	if err != nil {
		return Overlay{}, err
	}
	decision, err := turbostate.ResolveLaunch(ctx, q, bot)
	if err != nil {
		return Overlay{}, err
	}
	eff, apply := Resolve(bot, policy, isShare)
	return BuildTurbo(bot, eff, apply, decision), nil
}

func BuildTurbo(bot db.Bot, eff runtimepolicy.Effective, apply Apply, decision turbo.Decision) Overlay {
	effective := turbostate.Apply(bot, decision)
	out := Build(effective, eff, apply)
	out.Turbo = decision
	if decision.Applies {
		if out.Model == nil {
			out.Model = effective.Model
		}
		out.Effort = decision.Effort
	}
	return out
}

func PolicyRevNow(bot db.Bot, rolePolicy map[string]any, isShareBot bool, decision turbo.Decision) (string, error) {
	eff, _ := Resolve(bot, rolePolicy, isShareBot)
	return PolicyRevOf(eff, decision)
}
