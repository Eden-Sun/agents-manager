package start

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const musePersonaEnv = "TBH_EVAL_APPEND_SYSTEM_PROMPT_FILE"

type PersonaKind int

const (
	PersonaNotNeeded PersonaKind = iota
	PersonaStaged
	PersonaFailed
	PersonaFailedWithReason
	PersonaKeptInline
)

type StagedPersona struct {
	Kind   PersonaKind
	Name   string
	Reason string

	TierInArgv   bool
	EffortInArgv bool
	CodexHome    string
}

type PersonaInstaller interface {
	InstallPersona(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool)
	InstallGrokRules(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool)
	InstallCodexProfile(ctx context.Context, bot db.Bot, project db.Project, codexHome, text string) (string, error)
	ProjectCodexOverrides(ctx context.Context, bot db.Bot, project db.Project, codexHome string) (tier, effort bool)
	InstallAgyPersona(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool)
}

const codexProfileInlineNote = "這顆 codex bot 的參數已指定 -p／--profile，完整啟動指示無法走 profile；改以 -c developer_instructions= 帶入，" +
	"會被 herdr 的 900 bytes 指令上限截斷（只剩 AG Man 規則的前段）。要完整指示請拿掉 -p／--profile"

func StagePersona(ctx context.Context, inst PersonaInstaller, hosts Hosts, ids Identities, bot db.Bot, project db.Project, shimDir *string, env map[string]any, agent string, agentMD *string, identityArgs []string, forkNote *string) StagedPersona {
	staged := func(name string, ok bool) StagedPersona {
		if !ok {
			return StagedPersona{Kind: PersonaFailed}
		}
		return StagedPersona{Kind: PersonaStaged, Name: name}
	}
	full := func() string {
		f := setup.PersonaText(bot, agent, agentMD)
		if forkNote != nil {
			f += "\n\n" + *forkNote
		}
		return f
	}
	switch kinds.Harness(bot.Kind) {
	case "claude", "grok":
		f := full()
		if bot.Kind == "grok" {
			return staged(inst.InstallGrokRules(ctx, bot, project, shimDir, f))
		}
		return staged(inst.InstallPersona(ctx, bot, project, shimDir, f))
	case "codex":
		if hasProfileArg(identityArgs, botArgs(bot)) {
			if forkNote != nil {
				return StagedPersona{Kind: PersonaFailedWithReason, Reason: "fork 的 Codex 自訂 profile 無法注入完整身分提醒；請移除 -p／--profile"}
			}
			return StagedPersona{Kind: PersonaKeptInline, Reason: codexProfileInlineNote}
		}
		home, ok := CodexHomeDir(ctx, hosts, ids, project, env)
		if !ok {
			return StagedPersona{Kind: PersonaFailed}
		}
		name, err := inst.InstallCodexProfile(ctx, bot, project, home, full())
		if err != nil {
			return StagedPersona{Kind: PersonaFailedWithReason, Reason: err.Error()}
		}
		tier, effort := inst.ProjectCodexOverrides(ctx, bot, project, home)
		return StagedPersona{Kind: PersonaStaged, Name: name, CodexHome: home, TierInArgv: tier, EffortInArgv: effort}
	case "agy":
		inst.InstallAgyPersona(ctx, bot, project, shimDir, full())
		return StagedPersona{Kind: PersonaNotNeeded}
	case muse.Kind:
		return staged(inst.InstallPersona(ctx, bot, project, shimDir, full()))
	default:
		return StagedPersona{Kind: PersonaNotNeeded}
	}
}
