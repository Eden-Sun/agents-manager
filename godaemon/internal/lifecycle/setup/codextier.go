package setup

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (d Deps) ProjectCodexOverrides(ctx context.Context, bot db.Bot, project db.Project) (tier, effort bool) {
	dirs := []string{project.Path}
	if cwd := trimmedOpt(bot.Cwd); cwd != "" && cwd != project.Path {
		dirs = append(dirs, cwd)
	}
	for _, dir := range dirs {
		text, ok := d.readCodexProjectConfig(ctx, project.Host, strings.TrimRight(dir, "/")+"/.codex/config.toml")
		if !ok {
			return true, true
		}
		var doc map[string]any
		if _, err := toml.Decode(text, &doc); err != nil {
			return true, true
		}
		_, setsTier := doc["service_tier"]
		_, setsEffort := doc[codexEffortKey]
		tier, effort = tier || setsTier, effort || setsEffort
	}
	return tier, effort
}

func (d Deps) readCodexProjectConfig(ctx context.Context, host, path string) (string, bool) {
	if host == localHost {
		text, err := d.localProfileSnapshot(ctx, filepath.Clean(path))
		return text, err == nil
	}
	h, ok := d.Hosts.Lookup(ctx, host)
	if !ok {
		return "", false
	}
	reply, err := d.sshExec(ctx, h, remoteProfileReadScript(path))
	if err != nil {
		return "", false
	}
	text, perr := decodeRemoteProfile(path, reply)
	return text, perr == nil
}
