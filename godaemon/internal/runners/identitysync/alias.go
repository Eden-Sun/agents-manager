package identitysync

import (
	"maps"

	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/idalias"
)

type spec struct {
	envKey string
	bin    string
}

type aliasIdentity struct {
	cfg     config.IdentityCfg
	line    string
	blocked string
}

func syncableSpec(name string) (spec, bool) {
	kind, key, ok := idalias.Spec(name)
	return spec{envKey: key, bin: kind}, ok
}

func normalizeHome(value, home string) string {
	if home == "" {
		return value
	}
	if value == home {
		return "$HOME"
	}
	if rest, ok := strings.CutPrefix(value, home+"/"); ok {
		return "$HOME/" + rest
	}
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		return "$HOME/" + rest
	}
	return value
}

func normalizeEnv(env map[string]string, home string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = normalizeHome(v, home)
	}
	return out
}

func parseSyncAliases(out, home string) []aliasIdentity {
	found := map[string]aliasIdentity{}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "AM_ALIAS ") && !strings.HasPrefix(line, "AM_ALIAS_BLOCKED ") {
			continue
		}
		d, ok := idalias.Parse(line)
		if !ok || found[d.Name].blocked != "" {
			continue
		}
		a := aliasIdentity{cfg: config.IdentityCfg{Name: d.Name, Kind: d.Kind, Env: map[string]string{}, Args: []string{}}}
		if d.Blocked {
			a.blocked = idalias.Blocked
		} else {
			for k, v := range d.Env {
				normalized := normalizeHome(v, home)
				d.Command = strings.Replace(d.Command, k+"="+v, k+"="+normalized, 1)
				a.cfg.Env[k] = normalized
			}
			a.line = d.Line()
		}
		found[d.Name] = a
	}
	list := make([]aliasIdentity, 0, len(found))
	for _, name := range slices.Sorted(maps.Keys(found)) {
		list = append(list, found[name])
	}
	return list
}

func aliasLine(name string, env map[string]string) string {
	s, ok := syncableSpec(name)
	if !ok {
		return ""
	}
	if dir, ok := env[s.envKey]; ok {
		return "alias " + name + "='" + s.envKey + "=" + dir + " " + s.bin + "'"
	}
	return "alias " + name + "='" + s.bin + "'"
}

func dirsOf(env map[string]string) []string {
	out := []string{}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if strings.HasPrefix(env[k], "$HOME/") {
			out = append(out, env[k])
		}
	}
	return out
}
