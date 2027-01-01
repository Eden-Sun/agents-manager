package agy

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	DispatchSH              = "agy-hook.sh"
	WindowsSettingsFile     = "agy-statusline.json"
	ProbeBot                = "agy-readiness"
	PreToolUseMatcher       = "run_command|manage_task|call_mcp_tool|mcp_.*"
	KillGuardUnavailableMsg = killguard.UnavailableMsg
	GuardBoundSecs          = "3"
)

var HookEvents = [3]string{"SessionStart", "PreInvocation", "Stop"}

func SettingsPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

func HooksPath(home string) string {
	return filepath.Join(home, ".gemini", "config", "hooks.json")
}

func HookName(instance string) string {
	if instance != "" {
		return "agents-manager-" + instance
	}
	return "agents-manager"
}

func UnavailableDecision() string {
	s, _ := serdejson.MarshalSortedString(map[string]any{"decision": "deny", "reason": KillGuardUnavailableMsg})
	return s
}

func parseConfigObject(existing, what string) (map[string]any, error) {
	clean := strings.TrimSpace(strings.TrimLeft(existing, "\ufeff"))
	if clean == "" {
		return map[string]any{}, nil
	}
	v, err := serdejson.DecodeAny(clean)
	if err != nil {
		return nil, errors.New(what + " is not valid JSON: " + err.Error())
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New(what + " is not a JSON object")
	}
	return o, nil
}

func render(root map[string]any) (string, error) {
	s, err := serdejson.MarshalPrettySortedString(root)
	if err != nil {
		return "", err
	}
	return s + "\n", nil
}

func sameJSON(a, b any) bool {
	x, err1 := serdejson.MarshalSortedString(a)
	y, err2 := serdejson.MarshalSortedString(b)
	return err1 == nil && err2 == nil && x == y
}

func TrustedWorkspacesMerge(existing string, paths []string) (string, bool, error) {
	root, err := parseConfigObject(existing, "agy `settings.json`")
	if err != nil {
		return "", false, err
	}
	cur, ok := root["trustedWorkspaces"]
	if !ok {
		cur = []any{}
	}
	list, ok := cur.([]any)
	if !ok {
		return "", false, errors.New("`trustedWorkspaces` in agy `settings.json` is not an array")
	}
	changed := false
	for _, p := range paths {
		found := false
		for _, v := range list {
			if s, ok := v.(string); ok && s == p {
				found = true
				break
			}
		}
		if !found {
			list = append(list, p)
			changed = true
		}
	}
	if !changed {
		return "", false, nil
	}
	root["trustedWorkspaces"] = list
	out, err := render(root)
	return out, err == nil, err
}

func StatuslineCommand(dispatcher string) string {
	return hosts.SHQuote(dispatcher) + " state"
}

func SessionSettingsJSON(command string) string {
	settings, _ := serdejson.MarshalSortedString(map[string]any{
		"statusLine": map[string]any{"type": "command", "command": command, "stack_with_default": true},
	})
	return settings
}

func SessionSettingsArgs(dispatcher string) []string {
	return []string{"--settings", SessionSettingsJSON(StatuslineCommand(dispatcher))}
}

func StatuslineUnmerge(existing string) (string, bool, error) {
	root, err := parseConfigObject(existing, "agy `settings.json`")
	if err != nil {
		return "", false, err
	}
	m, ok := root["statusLine"].(map[string]any)
	if !ok {
		return "", false, nil
	}
	if c, ok := m["command"].(string); !ok || !strings.Contains(c, DispatchSH) {
		return "", false, nil
	}
	delete(root, "statusLine")
	out, err := render(root)
	return out, err == nil, err
}

func HooksMerge(existing, name, dispatcher string) (string, bool, error) {
	return hooksMergeWith(existing, name, dispatcher, "")
}

func HooksMergeRemote(existing, name, dispatcher, guard string) (string, bool, error) {
	return hooksMergeWith(existing, name, dispatcher, guard+" || printf '%s\\n' "+hosts.SHQuote(UnavailableDecision()))
}

func HooksMergeGuarded(existing, name, dispatcher string) (string, bool, error) {
	return hooksMergeWith(existing, name, dispatcher, hosts.SHQuote(dispatcher)+" PreToolUse")
}

func hooksMergeWith(existing, name, dispatcher, killGuard string) (string, bool, error) {
	quoted := hosts.SHQuote(dispatcher)
	return HooksMergeCommands(existing, name, func(event string) string { return quoted + " " + event }, killGuard)
}

func HooksMergeCommands(existing, name string, command func(event string) string, killGuard string) (string, bool, error) {
	root, err := parseConfigObject(existing, "agy `hooks.json`")
	if err != nil {
		return "", false, err
	}
	entry := map[string]any{"enabled": true}
	for _, event := range HookEvents {
		entry[event] = []any{map[string]any{"type": "command", "command": command(event), "timeout": 5}}
	}
	if killGuard != "" {
		entry["PreToolUse"] = []any{map[string]any{"matcher": PreToolUseMatcher, "hooks": []any{map[string]any{"type": "command", "command": killGuard, "timeout": 5}}}}
	}
	if cur, ok := root[name]; ok && sameJSON(cur, entry) {
		return "", false, nil
	}
	root[name] = entry
	out, err := render(root)
	return out, err == nil, err
}

func DispatchScript(exe, dataDir, instance string) string {
	gate := "[ -z \"${AM_INSTANCE:-}\" ] || { am_reply; exit 0; }\n"
	if instance != "" {
		gate = "[ \"${AM_INSTANCE:-}\" = " + hosts.SHQuote(instance) + " ] || { am_reply; exit 0; }\n"
	}
	e, d := hosts.SHQuote(exe), hosts.SHQuote(dataDir)
	guard := e + " hook agy --bot \"$AM_BOT_ID\" --port \"${AM_PORT:-7788}\" --data-dir " + d + " --event PreToolUse"
	return "#!/bin/sh\n" +
		"# agents-manager agy dispatcher (SPEC agy). Rewritten by the daemon on every agy bot start; no-op outside daemon panes.\n" +
		"# agy runs this synchronously and reads stdout as a decision: hook events answer `{}`, the status line prints nothing.\n" +
		"# PreToolUse 放行也是空的：1.4.7 把 `{}` 判成拒絕（tool call denied by pre-tool hook），空 stdout 才是「沒有決定」。\n" +
		"AM_EVENT=${1:-}\n" +
		"am_reply() { case $AM_EVENT in state|PreToolUse) ;; *) printf '{}\\n' ;; esac; }\n" +
		"[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || { am_reply; exit 0; }\n" +
		gate +
		"if [ \"$AM_EVENT\" = PreToolUse ]; then\n" +
		"# 廣域 kill 守門（#1884）：只有「要擋」時 hook 才印決策 JSON（以 `{` 開頭），原樣交給 agy；其餘一律 `{}`。\n" +
		"AM_TO=$(command -v timeout 2>/dev/null || command -v gtimeout 2>/dev/null)\n" +
		"am_guard() { if [ -n \"$AM_TO\" ]; then \"$AM_TO\" " + GuardBoundSecs + " " + guard + "; else exec 3<&0; AM_TF=$(mktemp) || return 1; " + guard + " <&3 >\"$AM_TF\" & AM_GP=$!; ( sleep " + GuardBoundSecs + "; kill -9 \"$AM_GP\" ) >/dev/null 2>&1 & AM_WD=$!; wait \"$AM_GP\"; AM_GRC=$?; kill \"$AM_WD\" 2>/dev/null; cat \"$AM_TF\"; rm -f \"$AM_TF\"; return \"$AM_GRC\"; fi 2>/dev/null; }\n" +
		"AM_OUT=$(am_guard); AM_RC=$?\n" +
		"[ \"$AM_RC\" -eq 0 ] || { printf '%s\\n' " + hosts.SHQuote(UnavailableDecision()) + "; exit 0; }\n" +
		"case $AM_OUT in '{'*) printf '%s\\n' \"$AM_OUT\"; exit 0 ;; esac\n" +
		"am_reply; exit 0\n" +
		"fi\n" +
		"if [ \"$AM_EVENT\" = SessionStart ] || [ \"$AM_EVENT\" = PreInvocation ]; then\n" +
		"AM_OUT=$(" + e + " hook agy --bot \"$AM_BOT_ID\" --port \"${AM_PORT:-7788}\" --data-dir " + d + " --event \"$AM_EVENT\" 2>/dev/null) || AM_OUT=\n" +
		"case $AM_OUT in '{'*) printf '%s\\n' \"$AM_OUT\"; exit 0 ;; esac\n" +
		"am_reply; exit 0\n" +
		"fi\n" +
		e + " hook agy --bot \"$AM_BOT_ID\" --port \"${AM_PORT:-7788}\" --data-dir " + d + " --event \"$AM_EVENT\" >/dev/null || true\n" +
		"am_reply\n" +
		"exit 0\n"
}
