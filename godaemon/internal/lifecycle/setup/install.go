package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

const (
	remoteStopHookBudget          = 8 * time.Second
	remoteStopHookReconcileBudget = 20 * time.Second
	herdrSkillTimeout             = 15 * time.Second
)

func herdrShimNames() []string { return []string{herdrshim.NameHerdr, herdrshim.NameAgm} }

func (d Deps) remoteBotDir(ctx context.Context, h Host, botID string) (RemoteHookPaths, error) {
	if !ports.ValidID(botID) {
		return RemoteHookPaths{}, errors.New("invalid bot id `" + botID + "` (must match ^[A-Za-z0-9_-]{1,64}$)")
	}
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return RemoteHookPaths{}, err
	}
	root := home + "/" + d.remoteRoot()
	dir := root + "/bots/" + botID
	return RemoteHookPaths{Dir: dir, HookSH: dir + "/hook.sh", Settings: dir + "/claude-settings.json", KillGuard: root + "/" + remoteKillGuardSH}, nil
}

func (d Deps) installRemoteHook(ctx context.Context, h Host, bot db.Bot, timeZone string, interrupt bool, runID string) (RemoteHookPaths, error) {
	p, err := d.remoteBotDir(ctx, h, bot.ID)
	if err != nil {
		return p, err
	}
	settings, err := prettyJSON(remoteClaudeSettings(p, bot, timeZone, interrupt))
	if err != nil {
		return p, err
	}
	sigLine := ""
	if kinds.Harness(bot.Kind) == "claude" {
		if file, sig, ok := d.Guard.Signature(bot, p, timeZone); ok {
			sigLine = "printf '%s' " + hosts.SHQuote(sig) + " > \"$D/" + file + "\"\n"
		}
	}
	museHooks := ""
	makeDir := "mkdir -p \"$D\"\n"
	permissions := "chmod go-rwx \"$D\"/* 2>/dev/null || true\n"
	if bot.Kind == muse.Kind {
		envPath, err := muse.RunEnvPath(p.Dir, runID)
		if err != nil {
			return p, err
		}
		hooks, err := muse.HooksJSON(shellJoin([]string{p.HookSH, muse.Kind, bot.ID, RemoteTokenSlot, envPath}), false)
		if err != nil {
			return p, err
		}
		hookPath, err := muse.RunHooksPath(p.Dir, runID)
		if err != nil {
			return p, err
		}
		permissions = "[ ! -L \"$D/hook.sh\" ] && [ ! -L \"$D/claude-settings.json\" ] || exit 1\n"
		root := strings.TrimSuffix(p.Dir, "/bots/"+bot.ID)
		makeDir = "R=" + hosts.SHQuote(root) + "\nmkdir -p \"$R\"\n" +
			"R=$(CDPATH= cd -P \"$R\" && pwd -P)\n" +
			"B=\"$R/bots\"\nD=\"$B/" + bot.ID + "\"\n" +
			"[ ! -L \"$B\" ] && [ ! -L \"$D\" ] || exit 1\nmkdir -p \"$D\"\n"
		museHooks = "(cd -P \"$D\" && [ \"$(pwd -P)\" = \"$D\" ] || exit 1\n" +
			"file=" + hosts.SHQuote(filepath.Base(hookPath)) + "\n" +
			"T=$(mktemp ./.muse-hooks.XXXXXXXX) || exit 1\ntrap 'rm -f \"$T\"' EXIT\n" +
			"cat > \"$T\" <<'AM_MUSE_HOOKS_EOF'\n" + hooks +
			"\nAM_MUSE_HOOKS_EOF\n[ ! -L \"$file\" ] && [ ! -d \"$file\" ] && mv -f \"$T\" \"./$file\")\n"
	}
	writeHelper := "am_write_file() {\n" +
		"  _dst=\"$1\"\n  _mode=\"$2\"\n" +
		"  _tmp=$(mktemp \"${_dst}.tmp.XXXXXX\") || return 1\n" +
		"  cat > \"$_tmp\" || { rm -f \"$_tmp\"; return 1; }\n" +
		"  chmod \"$_mode\" \"$_tmp\" || { rm -f \"$_tmp\"; return 1; }\n" +
		"  if [ -f \"$_dst\" ] && [ ! -L \"$_dst\" ] && cmp -s \"$_tmp\" \"$_dst\"; then\n" +
		"    chmod \"$_mode\" \"$_dst\" || { rm -f \"$_tmp\"; return 1; }\n" +
		"    rm -f \"$_tmp\"\n" +
		"    return 0\n" +
		"  fi\n" +
		"  if [ -d \"$_dst\" ]; then\n" +
		"    rm -f \"$_tmp\"\n" +
		"    return 1\n" +
		"  fi\n" +
		"  mv -f \"$_tmp\" \"$_dst\" || { rm -f \"$_tmp\"; return 1; }\n" +
		"}\n"
	script := "set -e\numask 077\nD=" + hosts.SHQuote(p.Dir) +
		"\n" + makeDir + "chmod 700 \"$D\"\n" + permissions + writeHelper + "am_write_file \"$D/hook.sh\" 700 <<'AM_HOOK_EOF'\n" + RemoteHookSH(d.remoteRoot()) +
		"AM_HOOK_EOF\nam_write_file \"$D/claude-settings.json\" 600 <<'AM_SETTINGS_EOF'\n" + string(settings) +
		"\nAM_SETTINGS_EOF\n" + sigLine + museHooks + "KG=" + hosts.SHQuote(p.KillGuard) +
		"\nKT=$(mktemp \"$KG.tmp.XXXXXX\")\ncat > \"$KT\" <<'AM_KILL_GUARD_EOF'\n" + d.Guard.Script() +
		"AM_KILL_GUARD_EOF\nchmod 700 \"$KT\"\nmv -f \"$KT\" \"$KG\"\nprintf 'AM_INSTALLED\\n'\n"
	out, err := d.sshExec(ctx, h, script)
	if err != nil {
		return p, err
	}
	if !strings.Contains(out, "AM_INSTALLED") {
		return p, errors.New("remote hook install did not confirm:\n" + strings.TrimSpace(out))
	}
	if bot.Kind == muse.Kind {
		d.pruneRemoteMuseStart(ctx, h, p.Dir, bot.ID, runID)
	}
	logger.Info("remote hook installed", "host", h.Name, "bot", bot.Name, "dir", p.Dir)
	return p, nil
}

func (d Deps) InstallShim(ctx context.Context, bot db.Bot, project db.Project) (string, bool) {
	dir, err := d.installShim(ctx, bot, project)
	if err != nil {
		logger.Warn("could not install the herdr shim", "bot", bot.Name, "host", project.Host, "error", err)
		return "", false
	}
	return dir, true
}

func (d Deps) installShim(ctx context.Context, bot db.Bot, project db.Project) (string, error) {
	optional := []struct {
		what  string
		names []string
	}{
		{"cargo build-slot shim", []string{"cargo"}},
		{"pkill/killall guard shim", []string{"pkill", "killall"}},
		{"bun test memory cap shim", []string{herdrshim.NameBun, herdrshim.NameBunx}},
	}
	names := herdrShimNames()
	if bot.Kind == muse.Kind {
		names = append(names, herdrshim.NameMuse)
	}
	if project.Host == localHost {
		botDir, err := d.Meta.BotDir(bot.ID)
		if err != nil {
			return "", err
		}
		if bot.Kind == muse.Kind {
			if err := d.prepareLocalMuseDir(ctx, botDir); err != nil {
				return "", err
			}
		}
		bin, err := d.InstallLocalShim(ctx, botDir, names)
		if err != nil {
			return "", err
		}
		for _, o := range optional {
			if _, err := d.InstallLocalShim(ctx, botDir, o.names); err != nil {
				logger.Warn("could not install the "+o.what, "bot", bot.Name, "error", err)
			}
		}
		return bin, nil
	}
	h, err := d.lookup(ctx, project.Host)
	if err != nil {
		return "", err
	}
	p, err := d.remoteBotDir(ctx, h, bot.ID)
	if err != nil {
		return "", err
	}
	if err := d.syncRemoteShims(ctx, h, p.Dir, names); err != nil {
		return "", err
	}
	for _, o := range optional {
		if err := d.syncRemoteShims(ctx, h, p.Dir, o.names); err != nil {
			logger.Warn("could not install the remote "+o.what, "bot", bot.Name, "host", project.Host, "error", err)
		}
	}
	return p.Dir + "/bin", nil
}

func (d Deps) syncRemoteShims(ctx context.Context, h Host, botDir string, names []string) error {
	r, err := herdrshim.SyncRemote(ctx, d.Exec, h.Fence, []string{botDir}, names, true)
	if err == nil && len(r.Failed) > 0 {
		err = errors.New("remote shim install failed: " + strings.Join(r.Failed, ", "))
	}
	return err
}

func (d Deps) prepareLocalMuseDir(ctx context.Context, dir string) error {
	for _, p := range []string{filepath.Dir(dir), dir, filepath.Join(dir, "bin")} {
		info, err := d.FS.Lstat(ctx, p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("muse directory is not a directory")
		}
	}
	return d.createPrivateDir(ctx, dir)
}

func (d Deps) localMuseArgs(ctx context.Context, dir, botID string, parts []string, runID string) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, errors.New("the muse shim needs a POSIX shell")
	}
	envPath, err := muse.RunEnvPath(dir, runID)
	if err != nil {
		return nil, err
	}
	parts = append(parts, "--env-file", envPath)
	hooks, err := muse.HooksJSON(shellJoin(parts), true)
	if err != nil {
		return nil, err
	}
	path, err := muse.RunHooksPath(dir, runID)
	if err != nil {
		return nil, err
	}
	info, err := d.FS.Lstat(ctx, dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("muse bot directory is not a directory")
	}
	if err := d.FS.WriteFileAtomic(ctx, path, []byte(hooks), 0o600); err != nil {
		return nil, err
	}
	d.pruneLocalMuseStart(ctx, dir, botID, runID)
	if _, err := d.InstallLocalShim(ctx, dir, []string{herdrshim.NameMuse}); err != nil {
		return nil, err
	}
	return muse.HookArgs(path), nil
}

func (d Deps) remoteCodexPaths(ctx context.Context, env map[string]string, h Host, root string) (codexHome, command string, err error) {
	hostHome, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return "", "", err
	}
	codexHome, err = codexHookHome(env, hostHome)
	if err != nil {
		return "", "", err
	}
	return codexHome, hosts.SHQuote(strings.TrimRight(hostHome, "/") + "/" + root + "/" + codexHookSH), nil
}

func (d Deps) reconcileRemoteStopHook(ctx context.Context, h Host, codexHome, command string, keepTrusted bool) bool {
	unlock, err := d.Codex.LockHome(ctx, h.Name, codexHome)
	if err != nil {
		logger.Warn("could not reconcile the remote Codex Stop hook; leaving it as is", "error", err)
		return false
	}
	defer unlock()
	bounded, cancel := context.WithTimeout(ctx, remoteStopHookReconcileBudget)
	defer cancel()
	kept, err := d.Codex.ReconcileRemote(bounded, h.Fence, codexHome, command, keepTrusted)
	if err != nil {
		logger.Warn("could not reconcile the remote Codex Stop hook; leaving it as is", "error", err)
		return false
	}
	return kept
}

func (d Deps) InjectedArgs(ctx context.Context, bot db.Bot, project db.Project, env map[string]string) ([]string, error) {
	switch kinds.Harness(bot.Kind) {
	case "claude", "codex", "grok", "agy", muse.Kind:
	default:
		return nil, errors.New("unknown bot kind " + bot.Kind)
	}
	restricted, err := db.CagedWorkspace(ctx, d.DB, bot.ID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	if restricted == nil {
		out = PermissionArgs(bot.Kind, bot.AutoApprove != 0, muse.IsAPIModel(trimmedOpt(bot.Model)))
	}
	if bot.Kind == muse.Kind {
		out = append(append(muse.LaunchArgs(), out...), museHUDArgs()...)
	}
	if bot.Kind == "agy" {
		out = append(out, "--no-server")
	}
	if bot.InjectHooks == 0 && restricted == nil {
		return out, nil
	}
	if restricted != nil && kinds.Harness(bot.Kind) != "claude" {
		return nil, errors.New("restricted share bot must be a claude bot")
	}
	runID := env["AM_RUN_ID"]
	stopHook := bot.Kind == "codex" && d.codexStopHook(ctx)
	var extra []string
	if project.Host != localHost {
		extra, err = d.remoteHookArgs(ctx, bot, project, env, restricted, stopHook, runID)
	} else {
		extra, err = d.localHookArgs(ctx, bot, env, restricted, stopHook, runID)
	}
	if err != nil {
		return nil, err
	}
	return append(out, extra...), nil
}

func (d Deps) remoteHookArgs(ctx context.Context, bot db.Bot, project db.Project, env map[string]string, restricted *string, stopHook bool, runID string) ([]string, error) {
	h, err := d.lookup(ctx, project.Host)
	if err != nil {
		return nil, err
	}
	timeZone := d.agentsConfig(ctx).TimeZone()
	interrupt := kinds.Harness(bot.Kind) == "claude" && d.InterruptHook(ctx, project.Host)
	paths, err := d.installRemoteHook(ctx, h, bot, timeZone, interrupt, runID)
	if err != nil {
		return nil, err
	}
	if restricted != nil {
		settings := remoteClaudeSettings(paths, bot, timeZone, interrupt)
		d.Share.CageSettings(settings, *restricted, env)
		data, err := prettyJSON(settings)
		if err != nil {
			return nil, err
		}
		if err := d.Share.WriteRemotePrivateFile(ctx, h.Fence, paths.Dir, "claude-settings.json", data); err != nil {
			return nil, err
		}
	}
	switch kinds.Harness(bot.Kind) {
	case "claude":
		return []string{"--settings", paths.Settings, "--verbose"}, nil
	case "codex":
		return d.remoteCodexArgs(ctx, bot, h, paths, env, stopHook)
	case "grok":
		if _, err := d.installRemoteGrokHook(ctx, h, env); err != nil {
			return nil, err
		}
		d.Guard.NoteStarted(ctx, h.Fence, paths, bot, timeZone)
	case "agy":
		var agyHome *string
		if v, ok := env["HOME"]; ok {
			agyHome = &v
		}
		if _, err := d.Hooks.InstallRemoteAgy(ctx, h.Fence, agyHome); err != nil {
			return nil, fmt.Errorf("refusing to start agy bot %s on %s without its kill guard (agy 1.5.25+ runs the tool when a PreToolUse hook cannot execute): %w", bot.Name, project.Host, err)
		}
		d.Guard.NoteStarted(ctx, h.Fence, paths, bot, timeZone)
		return agy.SessionSettingsArgs(strings.TrimSuffix(paths.KillGuard, remoteKillGuardSH) + agy.DispatchSH), nil
	case muse.Kind:
		if err := d.syncRemoteShims(ctx, h, paths.Dir, []string{herdrshim.NameMuse}); err != nil {
			return nil, err
		}
		hookPath, err := muse.RunHooksPath(paths.Dir, runID)
		if err != nil {
			return nil, err
		}
		return muse.HookArgs(hookPath), nil
	}
	return nil, nil
}

func notifyArgs(parts []string) ([]string, error) {
	list, err := marshalStrings(parts)
	if err != nil {
		return nil, err
	}
	return []string{"-c", "notify=" + list}, nil
}

func (d Deps) remoteCodexArgs(ctx context.Context, bot db.Bot, h Host, paths RemoteHookPaths, env map[string]string, stopHook bool) ([]string, error) {
	legacy, err := notifyArgs([]string{paths.HookSH, "codex", bot.ID, RemoteTokenSlot})
	if err != nil {
		return nil, err
	}
	root := d.remoteRoot()
	lookup, cancel := context.WithTimeout(ctx, remoteStopHookBudget)
	codexHome, command, pathErr := d.remoteCodexPaths(lookup, env, h, root)
	cancel()
	if pathErr == nil {
		observe, cancel := context.WithTimeout(ctx, remoteStopHookBudget)
		d.Codex.ObserveRemote(observe, h.Fence, codexHome, root)
		cancel()
	}
	if !stopHook {
		if pathErr == nil {
			d.reconcileRemoteStopHook(ctx, h, codexHome, command, false)
		}
		return legacy, nil
	}
	trusted, readyErr := false, pathErr
	if pathErr == nil {
		install, cancel := context.WithTimeout(ctx, remoteStopHookBudget)
		trusted, readyErr = d.Codex.InstallRemote(install, h.Fence, codexHome, root)
		cancel()
	}
	if (readyErr != nil || !trusted) && pathErr == nil {
		d.reconcileRemoteStopHook(ctx, h, codexHome, command, true)
	}
	return codexNotificationArgs(legacy, trusted, readyErr), nil
}

func (d Deps) localHookArgs(ctx context.Context, bot db.Bot, env map[string]string, restricted *string, stopHook bool, runID string) ([]string, error) {
	dir, err := d.Meta.BotDir(bot.ID)
	if err != nil {
		return nil, err
	}
	createDir := d.createPrivateDir
	if bot.Kind == muse.Kind {
		createDir = d.prepareLocalMuseDir
	}
	if err := createDir(ctx, dir); err != nil {
		return nil, err
	}
	parts := func(provider string) []string {
		return HookCmdParts(d.Meta.ExePath(), d.Meta.ListenPort(), bot.ID, provider, d.Meta.DataDir())
	}
	switch kinds.Harness(bot.Kind) {
	case "claude":
		hookParts := parts("claude")
		timeZone := d.agentsConfig(ctx).TimeZone()
		var settings map[string]any
		if isWindows {
			if v := windowsClaudeVersion(ctx); winenv.ClaudeHooksCannotRun(v) {
				return nil, fmt.Errorf("claude %s is too old for the Windows hooks and kill guard: update Claude Code to 2.1.139 or newer (winget upgrade --id Anthropic.ClaudeCode -e)", v)
			}
			settings = claudeSettingsWindows(hookParts, wantsRemoteControl(bot), bot.AutoApprove != 0, timeZone)
			withRoleConnectors(settings, bot)
			withAcceptEditsMvAllow(settings, bot)
			withWindowsKillGuard(settings, hookParts)
			if d.InterruptHook(ctx, localHost) {
				withWindowsInterruptHook(settings, hookParts)
			}
		} else {
			cmd := shellJoin(hookParts)
			statusline := shellJoin(StatuslineParts(hookParts))
			settings = ClaudeSettings(cmd, statusline, wantsRemoteControl(bot), bot.AutoApprove != 0, timeZone)
			withRoleConnectors(settings, bot)
			withAcceptEditsMvAllow(settings, bot)
			withKillGuard(settings, cmd)
			if d.InterruptHook(ctx, localHost) {
				withInterruptHook(settings, cmd)
			}
		}
		if restricted != nil {
			if bot.InjectHooks == 0 {
				settings = map[string]any{}
			}
			d.Share.CageSettings(settings, *restricted, env)
		}
		data, err := prettyJSON(settings)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, "claude-settings.json")
		if err := d.FS.WriteFileAtomic(ctx, path, data, 0o600); err != nil {
			return nil, err
		}
		return []string{"--settings", path, "--verbose"}, nil
	case "codex":
		return d.localCodexArgs(ctx, parts("codex"), env, stopHook)
	case "grok":
		return nil, d.Hooks.InstallLocalGrok(ctx, env)
	case "agy":
		if err := d.Hooks.InstallLocalAgy(ctx); err != nil {
			return nil, fmt.Errorf("refusing to start agy bot %s without its kill guard (agy 1.5.25+ runs the tool when a PreToolUse hook cannot execute): %w", bot.Name, err)
		}
		return agy.SessionSettingsArgs(filepath.Join(d.Meta.DataDir(), agy.DispatchSH)), nil
	case muse.Kind:
		return d.localMuseArgs(ctx, dir, bot.ID, parts(muse.Kind), runID)
	}
	return nil, nil
}

func (d Deps) localCodexArgs(ctx context.Context, parts []string, env map[string]string, stopHook bool) ([]string, error) {
	legacy, err := notifyArgs(parts)
	if err != nil {
		return nil, err
	}
	home, homeErr := d.localHome(ctx)
	codexHome := ""
	if homeErr == nil {
		codexHome, homeErr = codexHookHome(env, home)
	}
	if homeErr == nil {
		unlock, err := d.Codex.LockHome(ctx, localHost, codexHome)
		if err != nil {
			return nil, err
		}
		defer unlock()
		d.Codex.ObserveLocal(ctx, codexHome)
	}
	reconcile := func(keep bool) {
		if homeErr != nil {
			return
		}
		if err := d.Codex.ReconcileLocal(ctx, codexHome, keep); err != nil {
			logger.Warn("could not reconcile the local Codex Stop hook; leaving it as is", "error", err)
		}
	}
	if !stopHook {
		reconcile(false)
		return legacy, nil
	}
	trusted, readyErr := false, homeErr
	if homeErr == nil {
		trusted, readyErr = d.Codex.InstallLocal(ctx, codexHome)
	}
	if readyErr != nil || !trusted {
		reconcile(true)
	}
	return codexNotificationArgs(legacy, trusted, readyErr), nil
}

func (d Deps) InstallHerdrSkill(ctx context.Context, bot db.Bot, project db.Project, env map[string]string) {
	if kinds.Harness(bot.Kind) != "claude" {
		return
	}
	configDir := env["CLAUDE_CONFIG_DIR"]
	var err error
	if project.Host == localHost {
		err = d.installHerdrSkillLocal(ctx, configDir)
	} else {
		var h Host
		if h, err = d.lookup(ctx, project.Host); err == nil {
			err = d.installHerdrSkillRemote(ctx, h, configDir)
		}
	}
	if err != nil {
		logger.Warn("could not install the herdr skill", "bot", bot.Name, "host", project.Host, "error", err)
	}
}

func (d Deps) herdrSkillOutput(ctx context.Context, timeout time.Duration) (string, error) {
	fence, err := d.localFence(ctx)
	if err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.Exec.Exec(bounded, fence, "herdr --skill </dev/null", nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errors.New("`herdr --skill` 逾時（" + formatSeconds(timeout) + "s）")
		}
		return "", err
	}
	if res.ExitCode != 0 {
		return "", errors.New("`herdr --skill` failed: " + strings.TrimSpace(res.Stderr))
	}
	return strings.ToValidUTF8(res.Stdout, "�"), nil
}

func (d Deps) installHerdrSkillLocal(ctx context.Context, configDir string) error {
	raw, err := d.herdrSkillOutput(ctx, herdrSkillTimeout)
	if err != nil {
		return err
	}
	doc := HerdrSkillDoc(raw)
	base := configDir
	if strings.TrimSpace(base) == "" {
		home, err := d.localHome(ctx)
		if err != nil {
			return err
		}
		base = filepath.Join(home, ".claude")
	}
	dir := filepath.Join(base, "skills", "herdr")
	path := filepath.Join(dir, "SKILL.md")
	if data, err := d.FS.ReadFile(ctx, path, 0); err == nil && string(data) == doc {
		return nil
	}
	if err := d.FS.MkdirAll(ctx, dir, 0o755); err != nil {
		return err
	}
	if err := d.FS.WriteFileAtomic(ctx, path, []byte(doc), 0o644); err != nil {
		return err
	}
	logger.Info("herdr skill installed for claude", "path", path)
	return nil
}

func remoteSkillScript(dir, doc string) string {
	return "set -e\nD=" + hosts.SHQuote(dir) + "\nmkdir -p \"$D\"\nN=$(mktemp \"$D/.SKILL.md.XXXXXX\")\ntrap 'rm -f \"$N\"' EXIT\ncat > \"$N\" <<'AM_SKILL_EOF'\n" +
		trimEnd(doc) + "\nAM_SKILL_EOF\nif cmp -s \"$N\" \"$D/SKILL.md\" 2>/dev/null; then rm -f \"$N\"; else mv \"$N\" \"$D/SKILL.md\"; fi\nprintf 'AM_SKILL_OK\\n'\n"
}

func (d Deps) installHerdrSkillRemote(ctx context.Context, h Host, configDir string) error {
	raw, err := d.sshExec(ctx, h, hosts.RemotePathPrefix(h.RemotePath)+"herdr --skill")
	if err != nil {
		return err
	}
	if !strings.Contains(raw, "name:") {
		return errors.New("`herdr --skill` on `" + h.Name + "` did not look like a skill file")
	}
	base := configDir
	if strings.TrimSpace(base) == "" {
		home, err := d.Hosts.Home(ctx, h.Fence)
		if err != nil {
			return err
		}
		base = home + "/.claude"
	}
	dir := base + "/skills/herdr"
	out, err := d.sshExec(ctx, h, remoteSkillScript(dir, HerdrSkillDoc(raw)))
	if err != nil {
		return err
	}
	if !strings.Contains(out, "AM_SKILL_OK") {
		return errors.New("remote herdr skill install did not confirm:\n" + strings.TrimSpace(out))
	}
	logger.Info("herdr skill installed for claude", "host", h.Name, "dir", dir)
	return nil
}
