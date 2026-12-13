package clihooks

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type RemoteGuard struct {
	Exec     ports.HostExecPort
	Instance string
}

var _ setup.RemoteGuard = RemoteGuard{}

func (RemoteGuard) Script() string { return killguard.RemoteScript() }

func preToolUse(text string, path ...string) (any, bool) {
	cur := decodeObject(&text)
	if cur == nil {
		return nil, false
	}
	for _, k := range path {
		cur, _ = cur[k].(map[string]any)
	}
	return cur["PreToolUse"], true
}

func (g RemoteGuard) Signature(bot db.Bot, p setup.RemoteHookPaths, timeZone string) (string, string, bool) {
	i := strings.LastIndexByte(p.KillGuard, '/')
	if i < 0 {
		return "", "", false
	}
	root, guard := p.KillGuard[:i], setup.RemoteKillGuardCmd(p.KillGuard, bot.Kind)
	var pre any
	switch bot.Kind {
	case "claude", kinds.MuseClaude:
		pre = setup.RemoteClaudePreToolUse(p, bot, timeZone)
	case "grok":
		v, ok := preToolUse(GrokHooksMergedRemote(nil, root+"/"+setup.GrokDispatchSH, guard), "hooks")
		if !ok {
			return "", "", false
		}
		pre = v
	case "agy":
		name := agy.HookName(g.Instance)
		text, changed, err := agy.HooksMergeRemote("", name, root+"/"+agy.DispatchSH, guard)
		if err != nil || !changed {
			return "", "", false
		}
		v, ok := preToolUse(text, name)
		if !ok {
			return "", "", false
		}
		pre = v
	default:
		return "", "", false
	}
	sig, err := setup.GuardSignatureOf(pre)
	return setup.GuardSigFile, sig, err == nil
}

func (g RemoteGuard) NoteStarted(ctx context.Context, fence ports.HostFence, p setup.RemoteHookPaths, bot db.Bot, timeZone string) {
	_, sig, ok := g.Signature(bot, p, timeZone)
	if !ok {
		return
	}
	if _, err := (Remote{Exec: g.Exec, Fence: fence}).run(ctx, setup.GuardWriteScript(p.Dir, nil, &sig)); err != nil {
		slog.Warn("could not record the loaded kill-guard version", "host", fence.HostID, "bot", bot.Name, "error", err)
	}
}
