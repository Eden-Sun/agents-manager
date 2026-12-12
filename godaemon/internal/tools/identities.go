package tools

import (
	"sort"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/idalias"
	"strings"
)

func parseAliasSnapshot(out string) ([]Identity, []string) {
	found := make(map[string]Identity)
	refused := make(map[string]bool)
	for _, line := range rustLines(out) {
		if !strings.HasPrefix(line, "AM_ALIAS ") && !strings.HasPrefix(line, "AM_ALIAS_BLOCKED ") {
			continue
		}
		d, ok := idalias.Parse(line)
		if !ok || refused[d.Name] {
			continue
		}
		if d.Blocked {
			refused[d.Name] = true
			delete(found, d.Name)
		} else if contains(ShellIdentityNames, d.Name) {
			env := map[string]string{}
			if value, ok := d.Env[d.Key]; ok {
				env[d.Key] = value
			}
			found[d.Name] = Identity{Name: d.Name, Kind: d.Kind, Env: env}
		}
	}
	var identities []Identity
	for _, name := range ShellIdentityNames {
		if id, ok := found[name]; ok {
			identities = append(identities, id)
		}
	}
	var blocked []string
	for name := range refused {
		blocked = append(blocked, name)
	}
	sort.Strings(blocked)
	return identities, blocked
}

func ParseShellIdentities(out string) []Identity {
	identities, _ := parseAliasSnapshot(out)
	return identities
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
	return mergeIdentities(config, host, shell, shellKnown, nil)
}

func mergeIdentities(config []Identity, host string, shell []Identity, shellKnown bool, blocked []string) []SourcedIdentity {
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
		if !Hostless(i) && HostOrLocal(i) == host {
			push(i, SourceConfig)
		}
	}
	if host == LocalHost {
		for _, i := range config {
			if Hostless(i) {
				push(i, SourceConfig)
			}
		}
	}
	if shellKnown {
		for _, i := range shell {
			if !contains(blocked, i.Name) {
				push(i, SourceShell)
			}
		}
	}
	if host != LocalHost {
		for _, i := range config {
			if !Hostless(i) {
				continue
			}
			if contains(blocked, i.Name) || !shellKnown && contains(ShellIdentityNames, i.Name) {
				continue
			}
			push(i, SourceConfig)
		}
	}
	return out
}

func IdentitiesForHost(config []Identity, host string, shell []Identity, shellKnown bool) []Identity {
	return identityList(MergeIdentities(config, host, shell, shellKnown))
}

func (ht HostTools) IdentitiesForHost(config []Identity, host string, shellKnown bool) []Identity {
	return identityList(mergeIdentities(config, host, ht.ShellIdentities, shellKnown, ht.UnsyncableAliases))
}

func identityList(merged []SourcedIdentity) []Identity {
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

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
