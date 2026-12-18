package quotaagy

import (
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	AgyPoll          = 60 * time.Second
	AgyRemotePoll    = 10 * time.Minute
	ProbeTimeout     = 40 * time.Second
	PaneBegin        = "AM_AGY_BEGIN"
	PaneDone         = "AM_AGY_DONE="
	ProbeLabelPrefix = "am-quota-agy"
	TokenFile        = ".gemini/antigravity-cli/antigravity-oauth-token"
)

func exeOrAgy(exe *string) string {
	if exe == nil {
		return hosts.SHQuote("agy")
	}
	return hosts.SHQuote(*exe)
}

func EnvAssignments(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if !tools.ValidEnvName(k) {
			continue
		}
		b.WriteString(k + "=" + hosts.SHQuote(env[k]) + " ")
	}
	return b.String()
}

func ProbeScript(exe *string) string { return ProbeScriptWithEnv(exe, nil) }

func ProbeScriptWithEnv(exe *string, env map[string]string) string {
	x, assign := exeOrAgy(exe), EnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; ` +
		`(AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` usage --output-format json </dev/null 2>&1; echo $? > "$d/rc") | tee "$d/out"; ` +
		`rc=$(cat "$d/rc" 2>/dev/null || echo 1); ` +
		`if [ "$rc" -ne 0 ] && grep -qiE 'unknown|unrecognized|no such|invalid.*command|usage of agy' "$d/out" 2>/dev/null; then ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` -p /usage --output-format json </dev/null; rc=$?; fi; ` +
		`cd / ; rm -rf "$d"; exit $rc`
}

func IsProbeLabel(l string) bool { return l == ProbeLabelPrefix }

func PaneProbeCommand(exe *string) string { return PaneProbeCommandWithEnv(exe, nil) }

func PaneProbeCommandWithEnv(exe *string, env map[string]string) string {
	x, assign := exeOrAgy(exe), EnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`(AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` usage --output-format json </dev/null 2>&1; echo $? > "$d/rc") | tee "$d/out"; ` +
		`rc=$(cat "$d/rc" 2>/dev/null || echo 1); ` +
		`if [ "$rc" -ne 0 ] && grep -qiE 'unknown|unrecognized|no such|invalid.*command|usage of agy' "$d/out" 2>/dev/null; then ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` -p /usage --output-format json </dev/null 2>&1; rc=$?; fi; ` +
		`cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}

func PaneModelsCommand(exe *string, env map[string]string) string {
	x, assign := exeOrAgy(exe), EnvAssignments(env)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` models </dev/null 2>&1; rc=$?; cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}

func kickModelArgs(model *string) string {
	if model == nil {
		return ""
	}
	return "--model " + hosts.SHQuote(*model) + " "
}

func KickScriptWithEnv(exe *string, env map[string]string, model *string) string {
	x, assign, m := exeOrAgy(exe), EnvAssignments(env), kickModelArgs(model)
	return `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` --disable-slash-commands --print-timeout 60s --effort low ` + m + `-p hi </dev/null 2>&1; rc=$?; ` +
		`cd / ; rm -rf "$d"; exit $rc`
}

func PaneKickCommand(exe *string, env map[string]string, model *string) string {
	x, assign, m := exeOrAgy(exe), EnvAssignments(env), kickModelArgs(model)
	return `d=$(mktemp -d 2>/dev/null) && cd "$d" && { printf '\nAM_AGY_%s\n' BEGIN; ` +
		`AGY_CLI_DISABLE_AUTO_UPDATE=true ` + assign + x + ` --disable-slash-commands --print-timeout 60s --effort low ` + m + `-p hi </dev/null 2>&1; rc=$?; cd /; rm -rf "$d"; ` +
		`printf '\nAM_AGY_%s=%s\n' DONE "$rc"; } || printf '\nAM_AGY_%s=%s\n' DONE 1`
}
