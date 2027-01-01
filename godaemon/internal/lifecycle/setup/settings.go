package setup

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const RemoteTokenSlot = "-"

var isWindows = runtime.GOOS == "windows"

var windowsClaudeVersion = func(context.Context) string { return "" }

func HookCmdParts(exe string, port uint16, botID, provider, dataDir string) []string {
	return []string{exe, "hook", provider, "--bot", botID, "--port", strconv.Itoa(int(port)), "--data-dir", dataDir}
}

func StatuslineParts(hook []string) []string {
	out := []string{hook[0], "statusline"}
	return append(out, hook[3:]...)
}

func shellJoin(parts []string) string {
	out := make([]string, len(parts))
	for i, p := range parts {
		plain := true
		for _, c := range p {
			if !(c < 128 && (isLower(byte(c)) || isDigit(byte(c)) || (c >= 'A' && c <= 'Z') || strings.ContainsRune("-_./:=", c))) {
				plain = false
				break
			}
		}
		if plain {
			out[i] = p
		} else {
			out[i] = hosts.SHQuote(p)
		}
	}
	return strings.Join(out, " ")
}

func commandHook(cmd string) map[string]any {
	return map[string]any{"type": "command", "command": cmd, "timeout": 5}
}

func execCommandHook(parts []string) map[string]any {
	args := make([]any, 0, max(0, len(parts)-1))
	for _, a := range parts[1:] {
		args = append(args, a)
	}
	return map[string]any{"type": "command", "command": parts[0], "args": args, "timeout": 5}
}

func claudeSettingsWith(mkHook func() map[string]any, statusline string, wantsRemote, autoApprove bool, timeZone string, includePowerShell bool) map[string]any {
	group := func() []any { return []any{map[string]any{"hooks": []any{mkHook()}}} }
	matched := func(m string) map[string]any {
		return map[string]any{"matcher": m, "hooks": []any{mkHook()}}
	}
	post := []any{matched("Bash")}
	if includePowerShell {
		post = append(post, matched("PowerShell"))
	}
	post = append(post, matched("AskUserQuestion"))
	hooks := map[string]any{"PostToolUse": post}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Notification", "Stop", "PreCompact", "PostCompact", "StopFailure", "SubagentStart", "SubagentStop"} {
		hooks[event] = group()
	}
	mode := "default"
	if autoApprove {
		mode = "bypassPermissions"
	}
	settings := map[string]any{
		"tui":                               "default",
		"idleCompaction":                    false,
		"permissions":                       map[string]any{"defaultMode": mode},
		"remoteControlAtStartup":            wantsRemote,
		"hooks":                             hooks,
		"outputStyle":                       "Concise",
		"feedbackSurveyRate":                0,
		"spinnerTipsEnabled":                false,
		"crossSessionInbound":               "refuse",
		"skipDangerousModePermissionPrompt": true,
		"timeFormat":                        "24-hour",
		"timeZone":                          timeZone,
		"autoContinueAtUsageLimit":          false,
		"syncClaudeAiSkills":                false,
		"syncClaudeAiPlugins":               false,
		"disableClaudeAiConnectors":         true,
		"disableWorkflows":                  true,
	}
	if statusline != "" {
		settings["statusLine"] = map[string]any{"type": "command", "command": statusline}
	}
	return settings
}

func ClaudeSettings(hookCmd, statusline string, wantsRemote, autoApprove bool, timeZone string) map[string]any {
	return claudeSettingsWith(func() map[string]any { return commandHook(hookCmd) }, statusline, wantsRemote, autoApprove, timeZone, false)
}

func claudeSettingsWindows(hookParts []string, wantsRemote, autoApprove bool, timeZone string) map[string]any {
	return claudeSettingsWith(func() map[string]any { return execCommandHook(hookParts) }, "", wantsRemote, autoApprove, timeZone, true)
}

func withRoleConnectors(settings map[string]any, bot db.Bot) {
	if bot.Role != nil && (*bot.Role == "manager" || *bot.Role == "specialist") {
		settings["disableClaudeAiConnectors"] = false
	}
}

func botAcceptsEdits(bot db.Bot) bool {
	args := botArgs(bot)
	for i, a := range args {
		if a == "--permission-mode" && i+1 < len(args) && args[i+1] == "acceptEdits" {
			return true
		}
		if a == "--permission-mode=acceptEdits" {
			return true
		}
	}
	return false
}

func withAcceptEditsMvAllow(settings map[string]any, bot db.Bot) {
	if !botAcceptsEdits(bot) {
		return
	}
	perms, ok := settings["permissions"].(map[string]any)
	if !ok {
		return
	}
	perms["allow"] = []any{"Bash(mv *)"}
}

func hooksOf(settings map[string]any) map[string]any {
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	return hooks
}

func withKillGuard(settings map[string]any, hookCmd string) {
	guarded := hookCmd + " || { echo " + hosts.SHQuote(killGuardUnavailableMsg) + " >&2; exit 2; }"
	hooksOf(settings)["PreToolUse"] = []any{map[string]any{"matcher": "Bash", "hooks": []any{
		map[string]any{"type": "command", "command": guarded, "timeout": 5, "onFailure": "block"},
	}}}
}

func withWindowsKillGuard(settings map[string]any, hookParts []string) {
	h := execCommandHook(hookParts)
	h["onFailure"] = "block"
	hooksOf(settings)["PreToolUse"] = []any{map[string]any{"matcher": "Bash|PowerShell", "hooks": []any{h}}}
}

func withInterruptHook(settings map[string]any, hookCmd string) {
	if hooks, ok := settings["hooks"].(map[string]any); ok {
		hooks["Interrupt"] = []any{map[string]any{"hooks": []any{commandHook(hookCmd)}}}
	}
}

func withWindowsInterruptHook(settings map[string]any, hookParts []string) {
	if hooks, ok := settings["hooks"].(map[string]any); ok {
		hooks["Interrupt"] = []any{map[string]any{"hooks": []any{execCommandHook(hookParts)}}}
	}
}

func RemoteKillGuardCmd(path, provider string) string { return hosts.SHQuote(path) + " " + provider }

type RemoteHookPaths struct {
	Dir       string
	HookSH    string
	Settings  string
	KillGuard string
}

func remoteClaudeSettings(p RemoteHookPaths, bot db.Bot, timeZone string, interrupt bool) map[string]any {
	cmd := shellJoin([]string{p.HookSH, "claude", bot.ID, RemoteTokenSlot})
	statusline := shellJoin([]string{p.HookSH, "statusline", bot.ID, RemoteTokenSlot})
	settings := ClaudeSettings(cmd, statusline, wantsRemoteControl(bot), bot.AutoApprove != 0, timeZone)
	withRoleConnectors(settings, bot)
	withAcceptEditsMvAllow(settings, bot)
	withKillGuard(settings, RemoteKillGuardCmd(p.KillGuard, "claude"))
	if interrupt {
		withInterruptHook(settings, cmd)
	}
	return settings
}

func wantsRemoteControl(bot db.Bot) bool {
	for _, a := range botArgs(bot) {
		if a == "--remote-control" {
			return true
		}
	}
	return false
}

func prettyJSON(v any) ([]byte, error) { return serdejson.MarshalPrettySorted(v) }

func codexNotificationArgs(legacy []string, trusted bool, err error) []string {
	switch {
	case err != nil:
		logger.Warn("Codex Stop hook setup unavailable; retaining legacy notify")
	case !trusted:
		logger.Warn("Codex Stop hook is not trusted yet; retaining legacy notify")
	default:
		return []string{"-c", "notify=[]"}
	}
	return legacy
}

func codexHookHome(env map[string]string, home string) (string, error) {
	path := strings.TrimSpace(env["CODEX_HOME"])
	if path == "" {
		path = strings.TrimRight(home, "/") + "/.codex"
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("relative CODEX_HOME cannot prove the Stop hook trust source")
	}
	return path, nil
}
