package start

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type EnvironmentDeps interface {
	AgentName(projectLabel, botID string) string
	PrepareRestrictedBot(ctx context.Context, bot db.Bot, host string) (*string, error)
	InstallShim(ctx context.Context, bot db.Bot, project db.Project) (string, bool)
	PaneEnv(ctx context.Context, bot db.Bot, host, runID, agent string, shimDir *string, fence *ports.HostFence) (map[string]string, error)
	CageEnvironment(ctx context.Context, env map[string]any, bot db.Bot, host string) error
	LoadAgentMD(ctx context.Context, project db.Project, skipAgentsMDIn *string) (setup.AgentMD, error)
	PushUnreadableAlert(ctx context.Context, bot db.Bot, unreadable []string)
	InstallChildInstructions(ctx context.Context, bot db.Bot, project db.Project, shimDir *string, text string) (string, bool)
	StartupDigest(ctx context.Context, projectID, botID string) (string, bool, error)
	AgmNote(ctx context.Context, botID string) string
}

type StartEnvironment struct {
	Agent                  string
	Restricted             *string
	ShimDir                *string
	Env                    map[string]any
	AgentMD                setup.AgentMD
	ChildInstructionsReady bool
}

func (s *Service) StartEnvironment(ctx context.Context, deps EnvironmentDeps, bot db.Bot, project db.Project, runID, host string, fence *ports.HostFence) (StartEnvironment, error) {
	var out StartEnvironment
	out.Agent = deps.AgentName(project.Label, bot.ID)
	restricted, err := deps.PrepareRestrictedBot(ctx, bot, host)
	if err != nil {
		return out, lcOrUp(err)
	}
	out.Restricted = restricted
	if restricted == nil {
		if dir, ok := deps.InstallShim(ctx, bot, project); ok {
			out.ShimDir = &dir
		}
	}
	if bot.Kind == muse.Kind && (out.ShimDir == nil || !path.IsAbs(*out.ShimDir)) {
		return out, upstream("muse shim installation failed")
	}
	raw, err := deps.PaneEnv(ctx, bot, host, runID, out.Agent, out.ShimDir, fence)
	if err != nil {
		return out, up(err)
	}
	env := make(map[string]any, len(raw))
	for k, v := range raw {
		env[k] = v
	}
	if restricted != nil {
		if err := deps.CageEnvironment(ctx, env, bot, host); err != nil {
			return out, lcOrUp(err)
		}
	}
	var full setup.AgentMD
	if restricted == nil {
		if full, err = deps.LoadAgentMD(ctx, project, nil); err != nil {
			return out, up(err)
		}
	}
	childBase := full.Text
	md := full
	if restricted == nil && bot.Kind == "agy" {
		cwd := BotCwd(bot, project)
		own, err := deps.LoadAgentMD(ctx, project, &cwd)
		if err != nil {
			return out, up(err)
		}
		md = setup.AgentMD{Configured: full.Configured, Text: own.Text, Problems: full.Problems, Unreadable: full.Unreadable}
	}
	if restricted == nil && project.Mode == "expert" {
		role := "未分配"
		if bot.Role != nil {
			role = *bot.Role
		}
		var b strings.Builder
		b.WriteString(md.Text)
		b.WriteString(expertRoleSection(bot.ID, role))
		if extra, ok := ManagerRoleSection(bot.Role); ok {
			b.WriteString(extra)
		}
		if extra, ok := AdvisorRoleSection(bot.Role); ok {
			b.WriteString(extra)
		}
		if bot.Role != nil && (*bot.Role == "executor" || *bot.Role == "advisor") {
			b.WriteString(NoBgEndRule)
		}
		if extra, ok := DeputyRoleSection(bot.ID, bot.Role, project.DeputyBotID); ok {
			b.WriteString(extra)
		}
		if (bot.Role != nil && *bot.Role == "manager") || (project.DeputyBotID != nil && *project.DeputyBotID == bot.ID) {
			section, ok, err := deps.StartupDigest(ctx, project.ID, bot.ID)
			switch {
			case err != nil:
				slog.Warn("ledger startup digest skipped", "bot", bot.Name, "error", err)
			case ok:
				b.WriteString(section)
			}
		}
		md.Text = b.String()
	}
	if restricted == nil {
		if section, ok := SpecialistRoleSection(bot.Role, bot.Track); ok {
			md.Text += section
		}
		if project.Mode == "expert" {
			if section, ok := HistoryRuleSection(bot.Kind, bot.Role); ok {
				md.Text += section
			}
		}
	}
	if len(md.Problems) > 0 {
		reason := "agent md 有問題，這次啟動沒帶到：" + strings.Join(md.Problems, "；")
		if len(md.Unreadable) > 0 {
			reason += "。因為有指示檔讀不到，這次不關 CLI 自己的指示檔（CLAUDE.md／AGENTS.md 照常讀），免得 bot 兩邊都沒有規則"
		}
		slog.Warn(reason, "bot", bot.Name)
		s.systemNote(ctx, ports.BotID(bot.ID), reason)
	}
	if len(md.Unreadable) > 0 {
		deps.PushUnreadableAlert(ctx, bot, md.Unreadable)
	}
	if bot.Kind == "agy" && restricted == nil {
		if path, ok := setup.PersonaPath(out.ShimDir); ok {
			env["AM_PERSONA_FILE"] = path
		}
	}
	if bot.Kind == muse.Kind && restricted == nil {
		if path, ok := setup.PersonaPath(out.ShimDir); ok {
			env[musePersonaEnv] = path
		}
	}
	if md.CLIDocsDisabled() {
		env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] = "1"
	} else if md.Configured {
		env["AM_KEEP_CLI_DOCS"] = "1"
	}
	childWanted := md.Configured || md.Text != "" || bot.Kind == "grok"
	if restricted == nil {
		md.Text += deps.AgmNote(ctx, bot.ID)
		childBase += deps.AgmNote(ctx, "")
	}
	if childWanted {
		if path, ok := deps.InstallChildInstructions(ctx, bot, project, out.ShimDir, setup.ChildInstructions(childBase)); ok {
			out.ChildInstructionsReady = true
			env["AM_INSTRUCTIONS_FILE"] = path
		}
	}
	out.Env = env
	out.AgentMD = md
	return out, nil
}

func lcOrUp(err error) error {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return up(err)
}

type LauncherDeps interface {
	EnvironmentDeps
	PersonaDeps
	LaunchArgsDeps
	ModelLister
	EffortChecker
}

type ServiceLauncher struct {
	S    *Service
	Deps LauncherDeps
}

func (l ServiceLauncher) Prepare(ctx context.Context, req LaunchRequest) (LaunchPlan, error) {
	env, err := l.S.StartEnvironment(ctx, l.Deps, req.Bot, req.Project, string(req.RunID), req.Host, req.Fence)
	if err != nil {
		return LaunchPlan{}, err
	}
	if req.Phone != nil {
		if env.Restricted != nil {
			return LaunchPlan{}, conflict("phone_mode_unsupported", map[string]any{"bot_id": req.Bot.ID})
		}
		for k, v := range req.Phone.Env {
			env.Env[k] = v
		}
		if req.Bot, err = phoneBot(req.Bot); err != nil {
			return LaunchPlan{}, up(err)
		}
	}
	identityArgs, staged, err := l.S.StartPersona(ctx, l.Deps, req.Bot, req.Project, env.Restricted, env.ShimDir, env.Env, env.Agent, env.AgentMD, env.ChildInstructionsReady)
	if err != nil {
		return LaunchPlan{}, err
	}
	args, rev, err := l.S.StartLaunchArgs(ctx, l.Deps, l.Deps, l.Deps, req.Bot, req.Project, req.Host, env.Restricted, env.Env, identityArgs, env.Agent, env.AgentMD, staged)
	if err != nil {
		return LaunchPlan{}, err
	}
	if req.Phone != nil {
		args = permissionModeArgs(args, "manual")
		if err := req.Phone.Launching(req.RunID); err != nil {
			return LaunchPlan{}, up(err)
		}
	} else if l.S.d.PhoneMode != nil {
		args = ownModeArgs(args, l.S.d.PhoneMode(req.Bot.ID))
	}
	return LaunchPlan{Agent: env.Agent, Restricted: env.Restricted, ShimDir: env.ShimDir, Env: env.Env, Args: args, PolicyRev: &rev}, nil
}
