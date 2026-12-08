package tools

import (
	"sort"
	"strings"
)

func unquote(s string) string {
	t := trimSpace(s)
	for _, q := range []byte{'\'', '"'} {
		if len(t) >= 2 && t[0] == q && t[len(t)-1] == q {
			return t[1 : len(t)-1]
		}
	}
	return t
}

func configDirOf(cmd string) *string {
	const key = "CLAUDE_CONFIG_DIR="
	at := strings.Index(cmd, key)
	if at < 0 {
		return nil
	}
	for _, w := range strings.Fields(cmd[:at]) {
		if !strings.Contains(w, "=") {
			return nil
		}
	}
	rest := cmd[at+len(key):]
	var val string
	if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
		val = strings.SplitN(rest[1:], string(rest[0]), 2)[0]
	} else if f := strings.Fields(rest); len(f) > 0 {
		val = f[0]
	}
	val = trimSpace(val)
	if val == "" {
		return nil
	}
	return &val
}

func ParseShellIdentities(out string) []Identity {
	found := make(map[string]Identity)
	for _, line := range rustLines(out) {
		rest, ok := strings.CutPrefix(trimSpace(line), "AM_ALIAS ")
		if !ok {
			continue
		}
		rest = trimSpace(rest)
		rest = strings.TrimPrefix(rest, "alias ")
		name, body, ok := strings.Cut(rest, "=")
		if !ok {
			continue
		}
		name = trimSpace(name)
		if !contains(ShellIdentityNames, name) {
			continue
		}
		cmd := trimSpace(unquote(body))
		if !hasClaudeWord(cmd) {
			continue
		}
		env := map[string]string{}
		if dir := configDirOf(cmd); dir != nil {
			env["CLAUDE_CONFIG_DIR"] = *dir
		} else if strings.Contains(cmd, "CLAUDE_CONFIG_DIR=") {
			continue
		}
		found[name] = Identity{Name: name, Kind: claudeKind, Env: env}
	}
	var out2 []Identity
	for _, n := range ShellIdentityNames {
		if id, ok := found[n]; ok {
			out2 = append(out2, id)
		}
	}
	return out2
}

func hasClaudeWord(cmd string) bool {
	for _, w := range strings.Fields(cmd) {
		if w == "claude" || strings.HasSuffix(w, "/claude") {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type SourcedIdentity struct {
	Identity Identity
	Source   string
}

func MergeIdentities(config []Identity, host string, shell []Identity, shellKnown bool) []SourcedIdentity {
	if trimSpace(host) == "" {
		host = LocalHost
	}
	var out []SourcedIdentity
	push := func(i Identity, src string) {
		for _, x := range out {
			if x.Identity.Name == i.Name {
				return
			}
		}
		out = append(out, SourcedIdentity{Identity: i, Source: src})
	}
	for _, i := range config {
		if !i.Hostless() && i.HostOrLocal() == host {
			push(i, SourceConfig)
		}
	}
	if host == LocalHost {
		for _, i := range config {
			if i.Hostless() {
				push(i, SourceConfig)
			}
		}
	}
	if shellKnown {
		for _, i := range shell {
			push(i, SourceShell)
		}
	}
	if host != LocalHost {
		for _, i := range config {
			if !i.Hostless() {
				continue
			}
			if !shellKnown && contains(ShellIdentityNames, i.Name) {
				continue
			}
			push(i, SourceConfig)
		}
	}
	return out
}

func IdentitiesForHost(config []Identity, host string, shell []Identity, shellKnown bool) []Identity {
	merged := MergeIdentities(config, host, shell, shellKnown)
	list := make([]Identity, 0, len(merged))
	for _, m := range merged {
		list = append(list, m.Identity)
	}
	return WithBuiltinIdentities(list)
}

func BuiltinIdentities() []Identity {
	return []Identity{{Name: AgyDefaultIdentity, Kind: agyKind, Env: map[string]string{}}}
}

func WithBuiltinIdentities(list []Identity) []Identity {
	for _, b := range BuiltinIdentities() {
		if !hasName(list, b.Name) {
			list = append(list, b)
		}
	}
	return list
}

func hasName(list []Identity, name string) bool {
	for _, i := range list {
		if i.Name == name {
			return true
		}
	}
	return false
}

func IdentityForHost(list []Identity, name string) (Identity, bool) {
	for _, i := range list {
		if i.Name == name {
			return i, true
		}
	}
	if trimSpace(name) == agyKind {
		return Identity{Name: name, Kind: agyKind, Env: map[string]string{}}, true
	}
	return Identity{}, false
}

func IsBuiltinDefaultIdentity(kind, name string) bool {
	n := trimSpace(name)
	return kind == agyKind && (n == AgyDefaultIdentity || n == agyKind)
}

func ValidEnvName(k string) bool {
	if k == "" || (k[0] >= '0' && k[0] <= '9') {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func expandHome(value, home string) string {
	var out string
	switch {
	case value == "~":
		out = home
	case strings.HasPrefix(value, "~/"):
		out = home + "/" + value[2:]
	default:
		out = value
	}
	out = strings.ReplaceAll(out, "${HOME}", home)
	var b strings.Builder
	const word = "HOME"
	for i := 0; i < len(out); {
		if out[i] == '$' && strings.HasPrefix(out[i+1:], word) {
			end := i + 1 + len(word)
			boundary := end >= len(out) || !isIdentByte(out[end])
			if boundary {
				b.WriteString(home)
				i = end
				continue
			}
		}
		b.WriteByte(out[i])
		i++
	}
	return b.String()
}

func isIdentByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
