package setup

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func (d Deps) ProjectCodexOverrides(ctx context.Context, bot db.Bot, project db.Project) (tier, effort bool) {
	starts := []string{project.Path}
	if cwd := trimmedOpt(bot.Cwd); cwd != "" && cwd != project.Path {
		starts = append(starts, cwd)
	}
	var dirs []string
	for _, start := range starts {
		layers, ok := d.codexProjectLayers(ctx, project.Host, start)
		if !ok {
			return true, true
		}
		dirs = append(dirs, layers...)
	}
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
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

func (d Deps) codexProjectLayers(ctx context.Context, host, start string) ([]string, bool) {
	if host != localHost {
		return d.remoteCodexProjectLayers(ctx, host, start)
	}
	dir := filepath.Clean(start)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	var chain []string
	for at := dir; ; at = filepath.Dir(at) {
		chain = append(chain, at)
		_, err := d.FS.Stat(ctx, filepath.Join(at, ".git"))
		if err == nil {
			return chain, true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, false
		}
		if filepath.Dir(at) == at {
			return []string{dir}, true
		}
	}
}

func remoteCodexLayersScript(start string) string {
	return "set -eu\nd=" + hosts.SHQuote(start) + "\nif [ -d \"$d\" ]; then d=$(cd -P \"$d\" && pwd); fi\n" +
		"c=$d\nchain=$d\nwhile [ ! -e \"$c/.git\" ]; do\n  p=$(dirname \"$c\")\n  if [ \"$p\" = \"$c\" ]; then chain=$d; break; fi\n" +
		"  c=$p\n  chain=\"$chain\n$c\"\ndone\nprintf '%s\\nAM_LAYERS_END\\n' \"$chain\"\n"
}

func (d Deps) remoteCodexProjectLayers(ctx context.Context, host, start string) ([]string, bool) {
	h, ok := d.Hosts.Lookup(ctx, host)
	if !ok {
		return nil, false
	}
	reply, err := d.sshExec(ctx, h, remoteCodexLayersScript(start))
	if err != nil {
		return nil, false
	}
	list, ok := strings.CutSuffix(reply, "\nAM_LAYERS_END\n")
	if !ok || list == "" {
		return nil, false
	}
	return strings.Split(list, "\n"), true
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
