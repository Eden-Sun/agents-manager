package start

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PersonaDeps interface {
	PersonaInstaller
	InstallHerdrSkill(ctx context.Context, bot db.Bot, project db.Project, env map[string]string)
}

func (p StagedPersona) Reference() *string {
	if p.Kind == PersonaStaged {
		n := p.Name
		return &n
	}
	return nil
}

func stringEnv(env map[string]any) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func (s *Service) StartPersona(ctx context.Context, deps PersonaDeps, bot db.Bot, project db.Project, restricted, shimDir *string, env map[string]any, agent string, agentMD setup.AgentMD, childInstructionsReady bool) ([]string, StagedPersona, error) {
	var identityArgs []string
	var forkNote *string
	staged := StagedPersona{Kind: PersonaNotNeeded}
	if restricted == nil {
		identityArgs = IdentityArgs(ctx, s.d.Identities, bot, project.Host)
		note, err := s.forkIdentityNote(ctx, ports.BotID(bot.ID))
		if err != nil {
			return nil, staged, up(err)
		}
		forkNote = note
		var md *string
		if agentMD.Configured || agentMD.Text != "" {
			t := agentMD.Text
			md = &t
		}
		staged = StagePersona(ctx, deps, s.d.Hosts, s.d.Identities, bot, project, shimDir, env, agent, md, identityArgs, forkNote)
	}
	var refuse string
	switch {
	case staged.Kind == PersonaFailedWithReason:
		refuse = staged.Reason
	case staged.Kind == PersonaFailed:
		refuse = fmt.Sprintf("無法把 %s 的完整啟動指示寫進 bot 目錄；拒絕以遭截斷的系統提示啟動", bot.Kind)
	case bot.Kind == "grok" && !childInstructionsReady:
		refuse = "無法把 Grok 的完整啟動指示寫進 bot 目錄；拒絕以遭截斷的 --rules 啟動"
	}
	if refuse != "" {
		slog.Error(refuse, "bot", bot.Name)
		s.systemNote(ctx, ports.BotID(bot.ID), refuse)
		return nil, staged, upstream(refuse)
	}
	if staged.Kind == PersonaKeptInline {
		slog.Warn(staged.Reason, "bot", bot.Name)
		s.systemNote(ctx, ports.BotID(bot.ID), staged.Reason)
	}
	if restricted == nil {
		deps.InstallHerdrSkill(ctx, bot, project, stringEnv(env))
	}
	return identityArgs, staged, nil
}
