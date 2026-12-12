package identitysync

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type spec struct {
	prefix string
	kind   string
	envKey string
	bin    string
}

var syncable = []spec{
	{"cc", "claude", "CLAUDE_CONFIG_DIR", "claude"},
	{"co", "codex", "CODEX_HOME", "codex"},
	{"gk", "grok", "GROK_HOME", "grok"},
	{"ag", "agy", "HOME", "agy"},
}

type aliasIdentity struct {
	cfg     config.IdentityCfg
	line    string
	blocked string
}

func syncableSpec(name string) (spec, bool) {
	if len(name) != 3 || name[2] < '0' || name[2] > '6' || name == "ag0" {
		return spec{}, false
	}
	for _, s := range syncable {
		if s.prefix == name[:2] {
			return s, true
		}
	}
	return spec{}, false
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

func unquoteAliasBody(s string) string {
	t := strings.TrimSpace(s)
	for _, q := range []string{"'", `"`} {
		if len(t) >= 2 && strings.HasPrefix(t, q) && strings.HasSuffix(t, q) {
			return t[1 : len(t)-1]
		}
	}
	return t
}

func leadingEnvVar(cmd, key string) (string, bool) {
	before, rest, ok := strings.Cut(cmd, key+"=")
	if !ok {
		return "", false
	}
	if slices.ContainsFunc(strings.Fields(before), func(w string) bool { return !strings.Contains(w, "=") }) {
		return "", false
	}
	val := ""
	if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
		val, _, _ = strings.Cut(rest[1:], rest[:1])
	} else if f := strings.Fields(rest); len(f) > 0 {
		val = f[0]
	}
	val = strings.TrimSpace(val)
	return val, val != ""
}

func normalizeAliasCmd(cmd, home string) string {
	if home == "" {
		return cmd
	}
	return strings.ReplaceAll(cmd, home+"/", "$HOME/")
}

var sensitivePart = regexp.MustCompile(`(?i)(?:^|[\s;&|\x22\x27])([a-z_][a-z0-9_]*)=|(?:^|[\s;&|\x22\x27])(--[a-z0-9_-]+)`)

func credentialName(cmd string) string {
	for _, match := range sensitivePart.FindAllStringSubmatch(strings.ReplaceAll(cmd, `\`, ""), -1) {
		name := match[1]
		if name == "" {
			name = match[2]
		}
		upper := strings.ToUpper(name)
		for _, part := range []string{"TOKEN", "KEY", "SECRET", "PASSWORD", "CREDENTIAL", "AUTH"} {
			if strings.Contains(upper, part) {
				return name
			}
		}
	}
	return ""
}

func parseSyncAliases(out, home string) []aliasIdentity {
	found := map[string]aliasIdentity{}
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "AM_ALIAS ")
		if !ok {
			continue
		}
		rest = strings.TrimPrefix(strings.TrimSpace(rest), "alias ")
		name, body, ok := strings.Cut(rest, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		s, ok := syncableSpec(name)
		if !ok {
			continue
		}
		raw := strings.TrimSpace(unquoteAliasBody(body))
		if blocked := credentialName(raw); blocked != "" {
			found[name] = aliasIdentity{cfg: config.IdentityCfg{Name: name, Kind: s.kind, Env: map[string]string{}, Args: []string{}}, blocked: blocked}
			continue
		}
		if !slices.ContainsFunc(strings.Fields(raw), func(w string) bool { return w == s.bin || strings.HasSuffix(w, "/"+s.bin) }) {
			continue
		}
		if strings.ContainsAny(raw, "'\n\r") {
			continue
		}
		cmd := normalizeAliasCmd(raw, home)
		env := map[string]string{}
		if dir, ok := leadingEnvVar(cmd, s.envKey); ok {
			env[s.envKey] = normalizeHome(dir, home)
		} else if strings.Contains(cmd, s.envKey+"=") {
			continue
		}
		found[name] = aliasIdentity{cfg: config.IdentityCfg{Name: name, Kind: s.kind, Env: env, Args: []string{}}, line: "alias " + name + "='" + cmd + "'"}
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
		s = syncable[0]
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
