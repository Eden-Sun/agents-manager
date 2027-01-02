package setup

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

var codexLayersBudget = 10 * time.Second

func (d Deps) ProjectCodexOverrides(ctx context.Context, bot db.Bot, project db.Project, codexHome string) (tier, effort bool) {
	ctx, cancel := context.WithTimeout(ctx, codexLayersBudget)
	defer cancel()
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
		if filepath.Join(dir, ".codex") == filepath.Clean(codexHome) {
			continue
		}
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
	written := filepath.Clean(start)
	layers, ok := d.localCodexChain(ctx, written)
	resolved, err := filepath.EvalSymlinks(written)
	if !ok || err != nil || resolved == written {
		return layers, ok
	}
	more, ok := d.localCodexChain(ctx, resolved)
	return append(layers, more...), ok
}

func (d Deps) localCodexChain(ctx context.Context, dir string) ([]string, bool) {
	var chain []string
	for at := dir; ; at = filepath.Dir(at) {
		chain = append(chain, at)
		found, err := d.codexRootMarker(ctx, filepath.Join(at, ".git"))
		if err != nil {
			return nil, false
		}
		if found {
			return chain, true
		}
		if filepath.Dir(at) == at {
			return []string{dir}, true
		}
	}
}

func (d Deps) codexRootMarker(ctx context.Context, path string) (bool, error) {
	info, err := d.FS.Stat(ctx, path)
	if err == nil && info.IsDir() {
		_, err = d.FS.Stat(ctx, filepath.Join(path, "HEAD"))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func remoteCodexLayersScript(start string) string {
	return "set -eu\nprintf 'AM_LAYERS_BEGIN\\n'\ns=" + hosts.SHQuote(start) + "\nwalk() {\n  c=$1\n  chain=$1\n" +
		"  while [ ! -e \"$c/.git\" ] || { [ -d \"$c/.git\" ] && [ ! -e \"$c/.git/HEAD\" ]; }; do\n" +
		"    p=$(dirname \"$c\")\n    if [ \"$p\" = \"$c\" ]; then chain=$1; break; fi\n" +
		"    c=$p\n    chain=\"$chain\n$c\"\n  done\n  printf '%s\\n' \"$chain\"\n}\n" +
		"walk \"$s\"\nif [ -d \"$s\" ]; then\n  r=$(cd -P \"$s\" && pwd)\n  if [ \"$r\" != \"$s\" ]; then walk \"$r\"; fi\nfi\n" +
		"printf 'AM_LAYERS_END\\n'\n"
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
	body, begun := strings.CutPrefix(reply, "AM_LAYERS_BEGIN\n")
	list, ended := strings.CutSuffix(body, "\nAM_LAYERS_END\n")
	if !begun || !ended {
		return nil, false
	}
	layers := strings.Split(list, "\n")
	for _, dir := range layers {
		if !strings.HasPrefix(dir, "/") {
			return nil, false
		}
	}
	return layers, true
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
