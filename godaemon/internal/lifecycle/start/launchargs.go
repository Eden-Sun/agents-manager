package start

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
)

type RuntimeOverlay struct {
	Model     *string
	Effort    *string
	Env       map[string]string
	Args      []string
	PolicyRev string
}

func (o RuntimeOverlay) Onto(bot db.Bot) db.Bot {
	if o.Model != nil {
		bot.Model = o.Model
	}
	if o.Effort != nil {
		bot.Effort = o.Effort
	}
	return bot
}

type LaunchArgsDeps interface {
	InjectedArgs(ctx context.Context, bot db.Bot, project db.Project, env map[string]string) ([]string, error)
	InstallRestrictedPrompt(ctx context.Context, bot db.Bot, host, workspace string, env map[string]any) (string, error)
	RestrictedLaunchArgs(env map[string]any, promptPath string) []string
	OverlayFor(ctx context.Context, bot db.Bot) (RuntimeOverlay, error)
	SetCodexProfileEffort(ctx context.Context, bot db.Bot, project db.Project, codexHome string) error
}

func (s *Service) StartLaunchArgs(ctx context.Context, deps LaunchArgsDeps, lister ModelLister, effort EffortChecker, bot db.Bot, project db.Project, host string, restricted *string, env map[string]any, identityArgs []string, agent string, agentMD setup.AgentMD, staged StagedPersona) (args []string, policyRev, profileEffort string, err error) {
	injected, err := deps.InjectedArgs(ctx, bot, project, stringEnv(env))
	if err != nil {
		return nil, "", "", up(err)
	}
	args = append([]string{}, injected...)
	if restricted != nil {
		prompt, err := deps.InstallRestrictedPrompt(ctx, bot, host, *restricted, env)
		if err != nil {
			return nil, "", "", up(err)
		}
		args = append(args, deps.RestrictedLaunchArgs(env, prompt)...)
		overlay, err := deps.OverlayFor(ctx, bot)
		if err != nil {
			return nil, "", "", up(err)
		}
		modelBot := s.LaunchModelBot(ctx, lister, effort, bot, project.Host)
		args = append(args, setup.ModelArgs(overlay.Onto(modelBot))...)
		return args, overlay.PolicyRev, "", nil
	}
	var md *string
	if agentMD.Configured || agentMD.Text != "" {
		t := agentMD.Text
		md = &t
	}
	args = append(args, setup.PersonaArgsCLIDocs(bot, agent, md, staged.Reference(), agentMD.CLIDocsDisabled())...)
	overlay, err := deps.OverlayFor(ctx, bot)
	if err != nil {
		return nil, "", "", up(err)
	}
	modelBot := s.LaunchModelBot(ctx, lister, effort, bot, project.Host)
	modelBot = overlay.Onto(modelBot)
	if err := requireCodexModel(modelBot); err != nil {
		return nil, "", "", up(err)
	}
	profiled := bot.Kind == "codex" && staged.Kind == PersonaStaged
	effortCarried := profiled && !staged.EffortInArgv
	if profiled {
		if err := deps.SetCodexProfileEffort(ctx, modelBot, project, staged.CodexHome); err != nil {
			slog.Warn("could not write the codex effort into the profile; passing it on the command line", "bot", bot.Name, "error", err)
			effortCarried = false
		} else if effortCarried && modelBot.Effort != nil {
			profileEffort = strings.ToLower(strings.TrimSpace(*modelBot.Effort))
		}
	}
	args = append(args, setup.ModelArgsCarried(modelBot, profiled && !staged.TierInArgv, effortCarried)...)
	args = append(args, identityArgs...)
	args = append(args, botArgs(bot)...)
	args = append(args, overlay.Args...)
	if mc, ok := deps.(interface {
		MuseArgsRefusal(bot db.Bot, host string, extraArgs []string) string
	}); ok {
		extra := append(append(append([]string{}, identityArgs...), botArgs(bot)...), overlay.Args...)
		if msg := mc.MuseArgsRefusal(modelBot, host, extra); msg != "" {
			return nil, "", "", up(errors.New(msg))
		}
	}
	return args, overlay.PolicyRev, profileEffort, nil
}

func requireCodexModel(bot db.Bot) error {
	if bot.Kind != "codex" || (bot.Model != nil && strings.TrimSpace(*bot.Model) != "") {
		return nil
	}
	return errors.New("codex bot has no model set; choose one before starting, otherwise codex picks its own default model")
}
