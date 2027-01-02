package start

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func (s *Service) StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	return s.StartBotWith(ctx, botID, ports.StartOpts{})
}

func (s *Service) StartBotWith(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return "", upstream("bot_kind_unconfirmed")
	}
	if bot == nil {
		return "", notFound("bot")
	}
	kind := bot.Kind
	var host sql.NullString
	if found, err := s.queryRow(ctx, sqlBotHost, []any{botID}, &host); err == nil && found && host.Valid {
		var disabled sql.NullInt64
		if found, err := s.queryRow(ctx, sqlKindDisabled, []any{host.String, kind}, &disabled); err == nil && found && disabled.Int64 != 0 {
			return "", conflict("kind_disabled", map[string]any{"reason": "kind_disabled", "host": host.String, "kind": kind})
		}
	}
	if kinds.IsAPI(kind) {
		if opts.ForkSession != nil || opts.ForkSourceBot != nil || opts.ResumeSession != nil || opts.RequireIdle || opts.RefuseBackgroundJobs {
			return "", upstream("api_native_start_unconfirmed")
		}
		r := s.d.API.NativeStart(ctx, botID, opts.ResumeRequired)
		switch {
		case r.Refused != "":
			return "", conflict(r.Refused, map[string]any{"reason": r.Refused})
		case r.ActiveRun != "":
			return "", conflict("api_run_already_active", map[string]any{"reason": "api_run_already_active", "run_id": r.ActiveRun})
		case r.ModelFrom != nil || r.ModelTo != nil:
			return "", conflict("api_model_changed", map[string]any{"reason": "api_model_changed", "checkpoint_model": orNil(r.ModelFrom), "current_model": orNil(r.ModelTo)})
		case r.Unexpected || r.RunID == "":
			return "", upstream("api_native_start_unconfirmed")
		}
		return r.RunID, nil
	}
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return "", up(err)
	}
	defer guard.Unlock()
	return s.StartBotLockedWith(ctx, botID, opts)
}

func (s *Service) StartBotLockedWith(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	return s.startLocked(ctx, botID, opts, nil)
}

func (s *Service) startLocked(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	bot, err := s.loadBot(ctx, botID, opts)
	if err != nil {
		return "", err
	}
	project, err := s.project(ctx, bot.ProjectID)
	if err != nil {
		return "", up(err)
	}
	if project == nil {
		return "", notFound("project")
	}
	gate := s.d.Preflight.ExpertHostGate(project.Host)
	gate.Lock()
	held := true
	release := func() {
		if held {
			held = false
			gate.Unlock()
		}
	}
	defer release()
	host := project.Host
	if project, err = s.project(ctx, bot.ProjectID); err != nil {
		return "", up(err)
	}
	if project == nil {
		return "", notFound("project")
	}
	if project.Host != host {
		return "", conflict("project_host_changed", map[string]any{"bot_id": botID, "host": host, "now_on": project.Host, "retry": true})
	}
	session, err := s.startSession(ctx, *bot, *project, fence)
	if err != nil {
		return "", err
	}
	nudge, runID, err := s.insertRun(ctx, *bot, *project, session, opts)
	if err != nil {
		return "", err
	}
	err = s.startInner(ctx, *bot, *project, runID, session, opts, fence, release)
	if err == nil {
		s.setStartError(ctx, botID, nil, false)
		if nudge != nil {
			s.d.Nudges.Arm(ctx, *bot, runID, *nudge)
		}
		return runID, nil
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		if werr := s.write(ctx, func(q db.CoreConn) error {
			_, err := runstate.Transition(ctx, q, runID, []string{"starting"}, "exited", nil)
			return err
		}); werr != nil {
			slog.Warn("failed start could not be recorded as exited", "bot", bot.Name, "run", runID, "error", werr)
			s.d.Settle.Schedule(runID, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "starting"})
		}
	}
	s.notify(ctx, botID)
	return "", err
}

func (s *Service) notify(ctx context.Context, bot ports.BotID) {
	if err := s.d.Status.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

func (s *Service) loadBot(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (*db.Bot, error) {
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return nil, notFound("bot")
	}
	if kinds.IsAPI(bot.Kind) {
		return nil, upstream("api_native_start_unconfirmed")
	}
	if bot.ManagedBy == "child" {
		return nil, conflict("a spawned child is started by its parent agent, not from here", map[string]any{"parent_bot_id": orNil(bot.ParentBotID)})
	}
	if err := lcaux.RefuseDefaultSession(*bot); err != nil {
		return nil, err
	}
	if err := s.d.Preflight.RefuseHandedOff(ctx, botID); err != nil {
		return nil, err
	}
	existing, err := activeRun(ctx, s, botID)
	if err != nil {
		return nil, up(err)
	}
	if existing != nil {
		return nil, conflict("active run already exists", map[string]any{"run_id": existing.ID})
	}
	if opts.ResumeNative && opts.ResumeRequired {
		host, err := botHost(ctx, s, botID)
		if err != nil {
			return nil, up(err)
		}
		_, why, err := s.NativeResumePlan(ctx, *bot, host, false, opts.ResumeSession)
		if err != nil {
			return nil, err
		}
		if why != nil && (why.Reason != "no_session_id" || s.unsettledFork(ctx, botID) == nil) {
			return nil, cannotResume(botID, why.Reason)
		}
	}
	return bot, nil
}

func (s *Service) startSession(ctx context.Context, bot db.Bot, project db.Project, fence *ports.HostFence) (ports.SessionID, error) {
	session, ok := s.d.Routes.SessionForBot(ctx, bot, project.Host, fence)
	if !ok {
		if fence != nil {
			return "", hostSuperseded(bot.ID, project.Host)
		}
		return "", upstream(fmt.Sprintf("host `%s` is not configured", project.Host))
	}
	if fence != nil {
		if project.Host != fence.HostID {
			return "", hostSuperseded(bot.ID, project.Host)
		}
		if cur, err := s.d.Hosts.IsCurrent(ctx, *fence); err != nil || !cur {
			return "", hostSuperseded(bot.ID, project.Host)
		}
	}
	idn := str(bot.Identity)
	if idn == "" {
		return session, nil
	}
	if _, err := s.resolveHostIdentity(ctx, project.Host, idn); err != nil {
		return "", err
	}
	metaClaude := muse.IsMetaClaudeBot(bot.Kind, str(bot.Model))
	notLoggedIn := s.d.Identities.CachedLoggedOut(ctx, project.Host, idn)
	if notLoggedIn {
		if fresh := s.d.Identities.RecheckLogin(ctx, project.Host, idn); fresh != nil {
			notLoggedIn = !*fresh
		}
	}
	if notLoggedIn && !metaClaude {
		slog.Warn("explicit identity not logged in on host; refusing to start (fail closed)", "bot", bot.Name, "identity", idn, "host", project.Host)
		s.systemNote(ctx, bot.ID, fmt.Sprintf("身份 `%s` 在 %s 沒有登入，不啟動（不會退回這台機器的預設帳號）。請到 %s 用 `%s` 登入後再啟動這顆 bot。", idn, project.Host, project.Host, idn))
		if s.loginRefused != nil {
			s.loginRefused(ctx, bot, nil)
		}
		return "", conflict("identity_not_logged_in", map[string]any{
			"identity": idn, "host": project.Host, "login_required": true,
			"hint": fmt.Sprintf("身份 `%s` 在 %s 沒有登入；先在該主機用 `%s` 登入（例如 claude 的 `/login`），再重試啟動。", idn, project.Host, idn),
		})
	}
	if kinds.Harness(bot.Kind) == "claude" && !metaClaude && project.Host == localHost {
		if i := s.d.Identities.ForHost(ctx, project.Host, idn); i != nil {
			if home := s.d.Identities.LocalHome(); home != "" {
				dir := claudeAccountFileDir(i.Env, home, config.ExpandHome)
				if s.d.Identities.EnsureClaudeOnboarded(dir) {
					slog.Info("marked claude onboarding complete so the TUI skips the login menu", "bot", bot.Name, "identity", idn, "dir", dir)
				}
			}
		}
	}
	return session, nil
}

type forkRunKey struct{}

func ReserveForkRun(ctx context.Context) (context.Context, string) {
	id := db.NewULID()
	return context.WithValue(ctx, forkRunKey{}, id), id
}

func ForkRunID(ctx context.Context) string {
	if id, ok := ctx.Value(forkRunKey{}).(string); ok {
		return id
	}
	return db.NewULID()
}

func (s *Service) insertRun(ctx context.Context, bot db.Bot, project db.Project, session ports.SessionID, opts ports.StartOpts) (*string, ports.RunID, error) {
	nudge := s.d.Nudges.PriorRunEndedBusy(ctx, bot, opts.ResumeNative)
	runID := ForkRunID(ctx)
	identity := strings.TrimSpace(str(bot.Identity))
	var generation any
	if project.Host != localHost {
		if g := s.d.Hosts.TargetEpoch(ctx, project.Host); g != nil {
			generation = *g
		}
	}
	policy := project.ID + ":" + project.Host + ":" + project.Mode + ":" + str(bot.Role)
	err := s.write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlInsertRun, runID, bot.ID, session, identity, policy, s.d.Preflight.LaunchRev(bot), str(bot.Model), db.Now(), project.Host, generation)
		return err
	})
	if err != nil {
		if c := db.SQLiteExtendedCode(err); c == 2067 || c == 1555 {
			existing, rerr := activeRun(ctx, s, bot.ID)
			if rerr != nil {
				return nil, "", up(rerr)
			}
			var id any
			if existing != nil {
				id = existing.ID
			}
			return nil, "", conflict("active run already exists", map[string]any{"run_id": id})
		}
		return nil, "", up(err)
	}
	s.notify(ctx, bot.ID)
	return nudge, runID, nil
}

func (s *Service) startInner(ctx context.Context, bot db.Bot, project db.Project, runID ports.RunID, session ports.SessionID, opts ports.StartOpts, fence *ports.HostFence, launched func()) error {
	host, readyFence, client, err := s.connect(ctx, bot, project, session, fence)
	if err != nil {
		return err
	}
	plan, err := s.d.Launcher.Prepare(ctx, LaunchRequest{Bot: bot, Project: project, RunID: runID, Host: host, Fence: fence})
	if err != nil {
		return err
	}
	if err := s.recordDaemonURLInjected(ctx, runID, plan.Env); err != nil {
		return err
	}
	args, err := s.launchArgs(ctx, bot, runID, host, plan)
	if err != nil {
		return err
	}
	explicit := opts.ForkSession != nil || opts.ResumeSession != nil
	args, opts, err = s.forkAndResume(ctx, bot, project, runID, host, plan.Restricted, args, opts)
	if err != nil {
		return err
	}
	ws, tab, pane, err := s.paneAndLaunch(ctx, bot, project, runID, session, host, client, fence, plan, args, explicit)
	if err != nil {
		return err
	}
	launched()
	return s.finish(ctx, bot, runID, session, host, client, fence, readyFence, opts, ws, tab, pane)
}

func (s *Service) connect(ctx context.Context, bot db.Bot, project db.Project, session ports.SessionID, fence *ports.HostFence) (string, *ports.HostFence, HerdrClient, error) {
	host := project.Host
	readyFence, _ := s.d.Hosts.Fence(ctx, host)
	client, ok := s.d.Routes.Herdr(ctx, host, session, fence)
	if !ok {
		if fence != nil {
			return "", nil, nil, hostSuperseded(bot.ID, host)
		}
		return "", nil, nil, upstream(fmt.Sprintf("Herdr session `%s` for host `%s` is not configured", session, host))
	}
	if !s.d.Routes.SessionConnected(ctx, host, session, fence) {
		return "", nil, nil, upstream(fmt.Sprintf("host `%s` is not connected", host))
	}
	if err := s.d.Preflight.KindInstalled(ctx, host, bot.Kind); err != nil {
		if _, cerr := s.conversationID(ctx, bot.ID); cerr != nil {
			return "", nil, nil, up(cerr)
		}
		s.systemNote(ctx, bot.ID, err.Error())
		return "", nil, nil, bad(err.Error())
	}
	if warning := s.d.Preflight.ClaudeHookWarning(ctx, bot, host); warning != nil {
		slog.Warn(*warning, "bot", bot.Name, "host", host)
		s.systemNote(ctx, bot.ID, *warning)
	}
	return host, readyFence, client, nil
}

func (s *Service) recordDaemonURLInjected(ctx context.Context, runID ports.RunID, env map[string]any) error {
	v, _ := env["AM_DAEMON_URL"].(string)
	injected := int64(0)
	if v != "" {
		injected = 1
	}
	if _, err := s.exec(ctx, sqlDaemonURLInjected, injected, runID); err != nil {
		return up(err)
	}
	return nil
}

func (s *Service) execWarn(ctx context.Context, bot db.Bot, what, stmt string, args ...any) {
	if _, err := s.exec(ctx, stmt, args...); err != nil {
		slog.Warn(what, "bot", bot.Name, "error", err)
	}
}

func (s *Service) launchArgs(ctx context.Context, bot db.Bot, runID ports.RunID, host string, plan LaunchPlan) ([]string, error) {
	args := append([]string(nil), plan.Args...)
	s.execWarn(ctx, bot, "could not record the runtime policy revision for this run", sqlPolicyRev, orNil(plan.PolicyRev), runID)
	if bot.Kind != "codex" && bot.Kind != "agy" {
		return args, nil
	}
	flags, err := s.d.Flags.StartFlags(ctx)
	if err != nil {
		return nil, up(err)
	}
	if bot.Kind == "codex" {
		ii := codexInstantInterruptArgs(flags.CodexInstantInterrupt, plan.Restricted != nil)
		s.execWarn(ctx, bot, "could not record whether codex was launched with instant_interrupt", sqlCodexInstantInterrupt, boolInt(len(ii) > 0), runID)
		args = append(args, ii...)
		raw := s.cliVersionOutput(ctx, host, s.d.Effects.CodexVersionProbe(), "codex")
		if v, ok := cliVersionString(raw); ok {
			s.d.Effects.RememberCodexCLIVersion(runID, v)
			s.storeCLIVersion(ctx, runID, v)
		} else {
			slog.Debug("--version gave no version; leaving it unknown", "host", host, "what", "codex")
		}
		args = append(args, codexReviewerPinArgs(bot, args, raw)...)
	}
	if bot.Kind == "agy" {
		on := plan.Restricted == nil && flags.AgySendNowSteer
		launched := false
		if on {
			args, launched = applyAgySendNow(args)
		}
		s.execWarn(ctx, bot, "could not record whether agy was launched with send-immediately", sqlAgySendNow, boolInt(launched), runID)
		if on {
			if v := s.probeCLIVersion(ctx, host, tools.LoginAbsSh("agy")+"; \"$p\" --version", "agy"); v != nil {
				s.storeCLIVersion(ctx, runID, *v)
			}
		}
	}
	return args, nil
}

func (s *Service) storeCLIVersion(ctx context.Context, runID ports.RunID, version string) {
	if _, err := s.exec(ctx, sqlStoreCLIVersion, version, runID); err != nil {
		slog.Warn("could not record the cli version", "run", runID, "error", err)
	}
}

func (s *Service) cliVersionOutput(ctx context.Context, host, script, what string) string {
	out, err := s.d.Hosts.Stdout(ctx, host, script, 5*time.Second, what+" --version")
	if err != nil {
		return ""
	}
	return out
}

func (s *Service) probeCLIVersion(ctx context.Context, host, script, what string) *string {
	if v, ok := cliVersionString(s.cliVersionOutput(ctx, host, script, what)); ok {
		return &v
	}
	slog.Debug("--version gave no version; leaving it unknown", "host", host, "what", what)
	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) forkAndResume(ctx context.Context, bot db.Bot, project db.Project, runID ports.RunID, host string, restricted *string, args []string, opts ports.StartOpts) ([]string, ports.StartOpts, error) {
	if opts.ForkSession == nil {
		pending, err := s.PendingFork(ctx, bot)
		if err != nil {
			return nil, opts, up(err)
		}
		if pending != nil {
			opts.ForkSession, opts.ForkSourceBot = &pending.SessionID, &pending.SourceBot
		}
	}
	cwd := BotCwd(bot, project)
	if restricted != nil {
		cwd = *restricted
	}
	var resume *resumePlan
	if opts.ResumeNative {
		plan, failure, err := s.NativeResumePlan(ctx, bot, host, false, opts.ResumeSession)
		if err != nil {
			return nil, opts, err
		}
		switch {
		case failure == nil:
			resume = plan
		case failure.Reason == "no_session_id" && opts.ForkSession == nil && s.unsettledFork(ctx, bot.ID) != nil:
			from := s.unsettledFork(ctx, bot.ID)
			if from == nil {
				from = &forkSource{}
			}
			slog.Info("fork has no session of its own yet; forking again from its source", "bot", bot.Name, "from", from.SessionID)
			opts.ForkSession, opts.ForkSourceBot = &from.SessionID, &from.SourceBot
		default:
			if opts.ResumeRequired {
				return nil, opts, cannotResume(bot.ID, failure.Reason)
			}
			first := false
			if failure.Reason == "no_session_id" {
				f, err := s.isFirstContact(ctx, bot, runID)
				if err != nil {
					return nil, opts, err
				}
				first = f
			}
			if first {
				slog.Info("first start of a new bot; no earlier conversation to resume", "bot", bot.Name)
			} else if err := s.ContextLost(ctx, bot, failure.Reason, failure.SessionID); err != nil {
				return nil, opts, err
			}
		}
	}
	if opts.ForkSession != nil {
		from := *opts.ForkSession
		var fork []string
		if bot.Kind == "agy" {
			copied := s.d.Effects.AgyClone(ctx, bot, host, from, cwd, runID)
			if copied.Code != "" {
				return nil, opts, conflict("base_fork_failed", map[string]any{"session_id": from, "code": copied.Code, "cause": copied.Cause})
			}
			if copied.Err != nil {
				return nil, opts, up(copied.Err)
			}
			a, why := resumeArgsByKind("agy", copied.SessionID)
			if why != "" {
				return nil, opts, bad("cannot fork: " + why)
			}
			fork = a
		} else {
			a, why := ForkArgsByKind(bot.Kind, from)
			if why != "" {
				return nil, opts, bad("cannot fork: " + why)
			}
			fork = a
		}
		if kinds.Harness(bot.Kind) == "claude" {
			s.d.Transcripts.RewindAnchor(ctx, from)
			if opts.ForkSourceBot == nil {
				return nil, opts, bad("cannot fork: 沒有來源 bot")
			}
			var t sql.NullString
			if _, err := s.queryRow(ctx, sqlForkSourceTranscript, []any{*opts.ForkSourceBot, from}, &t); err != nil {
				return nil, opts, up(err)
			}
			if !t.Valid || strings.TrimSpace(t.String) == "" {
				return nil, opts, conflict("no_source_transcript", map[string]any{"session_id": from, "message": "來源對話的檔案位置沒有記下來，無法確認新身份底下找得到這段對話，不啟動。"})
			}
			if why := s.stageCrossIdentityTranscript(ctx, bot, host, t.String); why != "" {
				return nil, opts, conflict("fork_transcript_unavailable", map[string]any{"session_id": from, "cause": why})
			}
		}
		if bot.Kind == "codex" {
			args = append(fork, args...)
		} else {
			args = append(args, fork...)
		}
	}
	if resume != nil {
		if bot.Kind == "codex" {
			resumed := append(append([]string(nil), resume.Args...), codexResumeCwdArgs(botArgs(bot), cwd)...)
			args = append(resumed, args...)
		} else {
			args = append(args, resume.Args...)
		}
		if _, err := s.exec(ctx, sqlResumeSessionID, resume.SessionID, runID); err != nil {
			return nil, opts, up(err)
		}
		if kinds.Harness(bot.Kind) == "claude" {
			model, _ := runaux.ModelEffortFromArgv(bot.Kind, args)
			if err := resumecontext.Restore(ctx, s.d.Store, bot.ID, runID, resume.SessionID, nonEmpty(model)); err != nil {
				return nil, opts, up(err)
			}
		}
	}
	return args, opts, nil
}

func nonEmpty(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func (s *Service) paneAndLaunch(ctx context.Context, bot db.Bot, project db.Project, runID ports.RunID, session ports.SessionID, host string, client HerdrClient, fence *ports.HostFence, plan LaunchPlan, args []string, explicit bool) (string, string, string, error) {
	args = append(args, codexPaneGuardArgs(bot.Kind)...)
	if err := validateGrokLaunchArgs(bot.Kind, args); err != nil {
		return "", "", "", err
	}
	if kinds.Harness(bot.Kind) == "claude" {
		flags, err := s.d.Flags.StartFlags(ctx)
		if err != nil {
			return "", "", "", up(err)
		}
		if flags.ClaudeExcludeDynamic {
			args = append(args, claudeExcludeDynamicArgs(args)...)
		}
		if plan.Restricted == nil {
			note, err := s.forkIdentityNote(ctx, bot.ID)
			if err != nil {
				return "", "", "", up(err)
			}
			if note != nil {
				args = append(args, claudeForkPromptArgs(args)...)
			}
		}
		if sid, ok := claudeFreshSessionID(args); ok {
			if _, err := s.exec(ctx, sqlNativeSessionID, sid, runID); err != nil {
				return "", "", "", up(err)
			}
			args = append(args, "--session-id", sid)
		}
	}
	cwd := BotCwd(bot, project)
	if plan.Restricted != nil {
		cwd = *plan.Restricted
	}
	for _, w := range s.d.Preflight.Pretrust(ctx, bot, project.Host, cwd) {
		slog.Warn("could not pre-trust the working directory", "bot", bot.Name, "cwd", cwd, "warning", w)
	}
	if kinds.Harness(bot.Kind) == "claude" {
		for _, dir := range addDirArgs(args) {
			for _, w := range s.d.Preflight.Pretrust(ctx, bot, project.Host, dir) {
				slog.Warn("could not pre-trust an --add-dir directory", "bot", bot.Name, "dir", dir, "warning", w)
			}
		}
	}
	var root *freshRoot
	workspaceID := ""
	if session != "default" && project.WorkspaceID != nil {
		ws, err := client.WorkspaceGet(*project.WorkspaceID)
		if err != nil {
			return "", "", "", up(err)
		}
		if ws != nil {
			workspaceID = *project.WorkspaceID
		}
	}
	if workspaceID == "" {
		ws, rootPane, err := client.WorkspaceCreate(project.Path, project.Label, plan.Env)
		if err != nil {
			return "", "", "", up(err)
		}
		if session != "default" {
			if _, err := s.exec(ctx, sqlProjectWorkspace, ws.WorkspaceID, project.ID); err != nil {
				closer := client
				if bound, ok := client.(ContextBound); ok {
					closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					defer cancel()
					closer = bound.Within(closeCtx)
				}
				if closeErr := closer.WorkspaceClose(ws.WorkspaceID); closeErr != nil {
					slog.Warn("could not close workspace after recording on project failed", "workspace_id", ws.WorkspaceID, "project_id", project.ID, "error", closeErr)
				}
				return "", "", "", up(err)
			}
		}
		root = &freshRoot{pane: rootPane, cwd: project.Path}
		workspaceID = ws.WorkspaceID
	}
	pane, err := acquireRunPane(client, workspaceID, cwd, TabLabel(bot), plan.Env, root)
	if err != nil {
		return "", "", "", up(err)
	}
	paneID, tabID := pane.PaneID, pane.TabID
	g := newPaneGuard(client, workspaceID, tabID, paneID)
	if err := g.protect(s.execUp(ctx, sqlRunPane, workspaceID, paneID, tabID, runID)); err != nil {
		return "", "", "", err
	}
	if err := g.protect(s.execUp(ctx, sqlRunAgentName, plan.Agent, runID)); err != nil {
		return "", "", "", err
	}
	model, effort := runaux.ModelEffortFromArgv(bot.Kind, args)
	if effort == "" {
		effort = plan.ProfileEffort
	}
	fast := int64(0)
	if bot.Kind == "codex" && bot.Fast != 0 {
		fast = 1
	}
	for _, a := range args {
		if strings.Contains(a, `service_tier="priority"`) {
			fast = 1
			break
		}
	}
	if err := g.protect(s.execUp(ctx, sqlRunRuntime, orNil(nonEmpty(model)), orNil(nonEmpty(effort)), fast, runID)); err != nil {
		return "", "", "", err
	}
	if kinds.Harness(bot.Kind) == "claude" && !anyArg(args, "--resume", "-r", "--continue", "-c") {
		s.d.Effects.ClaudeLiveStartFresh(runID)
	}
	startCtx := ctx
	var museClient museProbeClient
	var musePID int64
	if bot.Kind == muse.Kind {
		var ok bool
		museClient, ok = client.(museProbeClient)
		if !ok || plan.ShimDir == nil || *plan.ShimDir == "" {
			g.cleanup()
			return "", "", "", upstream("muse shim check is unavailable")
		}
		var cancel context.CancelFunc
		startCtx, cancel = context.WithTimeout(ctx, museLaunchWait)
		defer cancel()
	}
	prepare := func() error {
		if museClient == nil && plan.ShimDir != nil {
			line := s.d.Effects.ShimExportLine(herdr.ShQuote(*plan.ShimDir))
			if err := client.PaneSendText(paneID, line); err != nil {
				slog.Warn("could not prepend the herdr shim to the pane PATH", "bot", bot.Name, "pane", paneID, "error", err)
			}
		}
		if line := claudeEnvUnsetLine(bot, plan.Env); line != "" {
			if err := client.PaneSendText(paneID, line); err != nil {
				if muse.IsMetaAPIBot(bot.Kind, bot.Model) {
					return err
				}
				slog.Warn("could not unset inherited anthropic env in the pane", "bot", bot.Name, "pane", paneID, "error", err)
			}
		}
		return nil
	}
	if err := prepare(); err != nil {
		g.cleanup()
		return "", "", "", up(err)
	}
	waitSince, refused, swapped := time.Now(), uint32(0), 0
	for attempt := uint32(0); attempt < 10; attempt++ {
		if fence != nil {
			cur, err := s.d.Hosts.IsCurrent(startCtx, *fence)
			if host != fence.HostID || err != nil || !cur {
				g.cleanup()
				return "", "", "", hostSuperseded(bot.ID, host)
			}
		}
		if museClient != nil {
			if err := startCtx.Err(); err != nil {
				g.cleanup()
				return "", "", "", up(err)
			}
			info, shell, err := museClient.MusePaneState(startCtx, paneID)
			if err != nil {
				g.cleanup()
				return "", "", "", up(err)
			}
			pid, idle, err := museShellPID(paneID, info, shell, musePID)
			if err != nil {
				g.cleanup()
				return "", "", "", up(err)
			}
			if !idle {
				if err := s.sleep(startCtx, time.Duration(300+200*attempt)*time.Millisecond); err != nil {
					g.cleanup()
					return "", "", "", up(err)
				}
				continue
			}
			musePID = pid
			if err := s.checkMuseShim(startCtx, museClient, paneID, *plan.ShimDir); err != nil {
				g.cleanup()
				return "", "", "", up(err)
			}
		}
		var launch error
		start := func(ctx context.Context) error {
			if err := s.metaLaunchDue(ctx, bot); err != nil {
				return err
			}
			if museClient != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				deadline, _ := ctx.Deadline()
				remaining := time.Until(deadline)
				if remaining <= 3*time.Second {
					return context.DeadlineExceeded
				}
				_, err := museClient.MuseStart(ctx, plan.Agent, paneID, args, uint64(remaining.Milliseconds()))
				return err
			}
			c := client
			if bound, ok := client.(ContextBound); ok {
				c = bound.Within(ctx)
			}
			_, err := c.AgentStart(plan.Agent, kinds.Harness(bot.Kind), paneID, args, 60_000)
			return err
		}
		if fence != nil {
			ran, err := s.d.Hosts.RunIfCurrent(startCtx, *fence, start)
			if !ran {
				g.cleanup()
				return "", "", "", hostSuperseded(bot.ID, host)
			}
			launch = err
		} else {
			launch = start(startCtx)
		}
		switch {
		case launch == nil:
			logPaneWait(startCtx, client, paneID, refused, waitSince, true)
			g.disarm()
			return workspaceID, tabID, paneID, nil
		case museClient == nil && paneNotReady(launch), museClient != nil && musePaneNotReady(launch):
			slog.Debug("pane is not an available shell yet", "bot", bot.Name, "attempt", attempt, "error", launch)
			refused++
			if museClient == nil && swapped < maxPaneSwaps && paneShellInherited(startCtx, client, paneID) {
				next, err := client.TabCreate(workspaceID, cwd, TabLabel(bot), plan.Env)
				if err != nil {
					g.cleanup()
					return "", "", "", up(err)
				}
				slog.Warn("the new shell has older processes under its process id; using another pane", "bot", bot.Name, "pane", paneID, "next_pane", next.PaneID)
				replacement := newPaneGuard(client, workspaceID, next.TabID, next.PaneID)
				if err := replacement.protect(s.execUp(ctx, sqlRunPane, workspaceID, next.PaneID, next.TabID, runID)); err != nil {
					g.cleanup()
					return "", "", "", err
				}
				g.cleanup()
				g, paneID, tabID = replacement, next.PaneID, next.TabID
				swapped++
				if err := prepare(); err != nil {
					g.cleanup()
					return "", "", "", up(err)
				}
				continue
			}
			if err := s.sleep(startCtx, time.Duration(300+200*attempt)*time.Millisecond); err != nil {
				g.cleanup()
				return "", "", "", up(err)
			}
		case agentNameTaken(launch):
			target, occupant, rerr := s.reattachTakenAgent(ctx, bot, runID, client, plan.Agent, explicit)
			g.cleanup()
			if rerr != nil {
				return "", "", "", rerr
			}
			if target != nil {
				return target[0], target[1], target[2], nil
			}
			shown := "?"
			if occupant != nil {
				shown = *occupant
			}
			return "", "", "", conflict("agent_name_taken", map[string]any{
				"bot_id": bot.ID, "run_id": runID, "occupant_pane_id": orNil(occupant),
				"message": fmt.Sprintf("herdr 說名字 `%s` 還被 pane %s 占著，證據不足（終端、名字、kind 或設定對不上），不接回、也不關掉它", plan.Agent, shown),
			})
		default:
			g.cleanup()
			return "", "", "", up(launch)
		}
	}
	logPaneWait(startCtx, client, paneID, refused, waitSince, false)
	g.cleanup()
	return "", "", "", upstream(fmt.Sprintf("pane %s never became an available shell", paneID))
}

func anyArg(args []string, want ...string) bool {
	for _, a := range args {
		for _, w := range want {
			if a == w {
				return true
			}
		}
	}
	return false
}

func (s *Service) execUp(ctx context.Context, stmt string, args ...any) error {
	if _, err := s.exec(ctx, stmt, args...); err != nil {
		return up(err)
	}
	return nil
}

func (s *Service) reattachTakenAgent(ctx context.Context, bot db.Bot, runID ports.RunID, client HerdrClient, agent string, explicit bool) (*[3]string, *string, error) {
	occ, err := client.AgentGet(agent)
	if err != nil {
		return nil, nil, up(err)
	}
	if occ == nil {
		return nil, nil, nil
	}
	occupant := occ.PaneID
	refuse := func() (*[3]string, *string, error) { return nil, &occupant, nil }
	if explicit || str(occ.Agent) != kinds.Harness(bot.Kind) || occ.Agent == nil || occ.Name == nil || *occ.Name != agent {
		return refuse()
	}
	terminal := strings.TrimSpace(str(occ.TerminalID))
	if terminal == "" {
		return refuse()
	}
	old, err := s.runBySelectStar(ctx, sqlReattachOldRun, bot.ID, terminal, runID)
	if err != nil {
		return nil, nil, up(err)
	}
	if old == nil {
		return refuse()
	}
	var busy int64
	if _, err := s.queryRow(ctx, sqlPaneBusy, []any{occ.PaneID, runID}, &busy); err != nil {
		return nil, nil, up(err)
	}
	if busy > 0 {
		return refuse()
	}
	current, err := fetchRun(ctx, s, runID)
	if err != nil {
		return nil, nil, up(err)
	}
	if current == nil {
		return nil, nil, notFound("run")
	}
	fast := func(r *db.Run) int64 {
		if r.RuntimeFast == nil {
			return 0
		}
		return *r.RuntimeFast
	}
	if str(current.RuntimeIdentity) != str(old.RuntimeIdentity) || !samePtr(current.RuntimeModel, old.RuntimeModel) ||
		!samePtr(current.RuntimeEffort, old.RuntimeEffort) || fast(current) != fast(old) {
		return refuse()
	}
	n, err := s.exec(ctx, sqlReattachBind, occ.WorkspaceID, occ.PaneID, occ.TabID, terminal, orNil(old.NativeSessionID), agent, runID)
	if err != nil {
		return nil, nil, up(err)
	}
	if n == 0 {
		return refuse()
	}
	return &[3]string{occ.WorkspaceID, occ.TabID, occ.PaneID}, nil, nil
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Service) waitReady(ctx context.Context, bot db.Bot, runID ports.RunID, client HerdrClient, paneID string, until []herdr.AgentStatus) (herdr.AgentStatus, *string, error) {
	if kinds.Harness(bot.Kind) != "claude" || s.d.ScreenProvesIdle == nil || s.d.Clock == nil {
		info, err := client.AgentWaitReady(bot.Kind, paneID, until, 60_000)
		if err != nil {
			return "", nil, err
		}
		return info.AgentStatus.Normalized(), lcaux.HerdrSessionID(info), nil
	}
	run := db.Run{ID: string(runID), BotID: bot.ID, PaneID: &paneID}
	start := s.d.Clock.MonoNow()
	var lastErr error
	trues := 0
	checked := false
	var lastCheck ports.MonoTime
	for {
		asked := s.d.Clock.MonoNow()
		info, err := client.AgentWaitReady(bot.Kind, paneID, until, 1_000)
		if s.d.Clock.Since(asked) < 500*time.Millisecond && (err != nil || !readyStatus(until, info.AgentStatus.Normalized())) {
			if got, gerr := client.AgentGet(paneID); gerr != nil || got == nil {
				if err == nil {
					err = errors.New("agent is gone")
				}
				return "", nil, err
			}
			if serr := s.sleep(ctx, time.Second); serr != nil {
				return "", nil, serr
			}
		}
		if err == nil {
			if st := info.AgentStatus.Normalized(); readyStatus(until, st) {
				return st, lcaux.HerdrSessionID(info), nil
			}
			lastErr = nil
		} else {
			lastErr = err
		}
		if ctx.Err() != nil {
			break
		}
		now := s.d.Clock.MonoNow()
		if !checked || now-lastCheck >= ports.MonoTime(2*time.Second) {
			checked = true
			lastCheck = now
			if s.d.ScreenProvesIdle(ctx, run) {
				trues++
				if trues >= 2 {
					if got, gerr := client.AgentGet(paneID); gerr == nil && got != nil {
						return herdr.StatusIdle, lcaux.HerdrSessionID(*got), nil
					}
				}
			} else {
				trues = 0
			}
		}
		if s.d.Clock.Since(start) >= 60*time.Second {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("agent.wait did not settle within 60s")
	}
	return "", nil, lastErr
}

func readyStatus(until []herdr.AgentStatus, st herdr.AgentStatus) bool {
	for _, u := range until {
		if u == st {
			return true
		}
	}
	return false
}

func (s *Service) finish(ctx context.Context, bot db.Bot, runID ports.RunID, session ports.SessionID, host string, client HerdrClient, fence, readyFence *ports.HostFence, opts ports.StartOpts, workspaceID, tabID, paneID string) error {
	s.d.Routes.WatchPane(ctx, host, session, paneID)
	until := []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusDone, herdr.StatusBlocked}
	var status herdr.AgentStatus
	var readySession *string
	status, readySession, err := s.waitReady(ctx, bot, runID, client, paneID, until)
	if err != nil {
		slog.Warn("agent.wait did not settle", "bot", bot.Name, "error", err)
		got, gerr := client.AgentGet(paneID)
		if gerr != nil || got == nil {
			ClosePaneAndTab(client, &workspaceID, &tabID, paneID)
			return up(err)
		}
		status, readySession = got.AgentStatus.Normalized(), lcaux.HerdrSessionID(*got)
	}
	if bot.Kind == "codex" && opts.ForkSession != nil && readySession != nil && *readySession != *opts.ForkSession {
		if _, err := s.exec(ctx, sqlCodexForkSession, *readySession, runID); err != nil {
			slog.Warn("the forked codex session could not be recorded on its run", "bot", bot.Name, "run", runID, "session", *readySession, "error", err)
		}
	}
	expected := fence
	if expected == nil {
		expected = readyFence
	}
	status = s.d.Effects.AfterStartResumeMenu(ctx, bot.Kind, runID, status, expected)
	s.d.Effects.SpawnBootVersionRead(ctx, client, expected, bot.Kind, bot.ID, runID, paneID)
	st := string(status)
	var moved runstate.Moved
	if err := s.write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Transition(ctx, q, runID, []string{"starting"}, "running", &st)
		return err
	}); err != nil {
		slog.Warn("the agent is up but its run could not be recorded as running", "bot", bot.Name, "run", runID, "error", err)
		s.d.Settle.Schedule(runID, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: "starting"})
		return ports.NewLcUncommitted("start_state_uncommitted", runID, "agent 已經在跑，但 run 的狀態寫不進 DB；已排重試，會照 herdr 的狀態收斂成 running", err.Error())
	}
	if moved == runstate.Lost {
		slog.Warn("the run ended while it was starting; not bringing it back", "bot", bot.Name, "run", runID)
		return upstream(fmt.Sprintf("run %s ended while it was starting (its pane went away)", runID))
	}
	if bot.Kind == "codex" {
		s.d.Effects.ScheduleCodexNoticeCapture(bot.ID, runID)
	}
	_ = s.d.Effects.ApplyGrokStartupEffort(ctx, bot, runID, paneID, client)
	s.notify(ctx, bot.ID)
	return nil
}

func (s *Service) runBySelectStar(ctx context.Context, stmt string, args ...any) (*db.Run, error) {
	var id string
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for i, c := range cols {
			if c == "id" {
				id = fmt.Sprint(vals[i])
			}
		}
		return rows.Close()
	})
	if err != nil || id == "" {
		return nil, err
	}
	return fetchRun(ctx, s, id)
}
