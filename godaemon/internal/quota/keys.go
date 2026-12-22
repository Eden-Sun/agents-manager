package quota

import (
	"fmt"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type IdentityCfg struct {
	Name string
	Kind string
	Env  map[string]string
}

type Identities interface {
	IdentityForHost(host, name string) (IdentityCfg, bool)
	HostToolsDetected(host string) bool
}

func ConfigDirVar(kind string) (string, bool) {
	switch kind {
	case "claude":
		return "CLAUDE_CONFIG_DIR", true
	case "codex":
		return "CODEX_HOME", true
	case "grok":
		return "GROK_HOME", true
	case "agy":
		return "HOME", true
	case "muse":
		return "XDG_CONFIG_HOME", true
	}
	return "", false
}

func QuotaKey(host, base string) string {
	if host == LocalHost {
		return base
	}
	return host + "/" + base
}

func QuotaBase(kind string, identity *string) string {
	if id := trimmed(identity); id != "" {
		return kind + ":" + id
	}
	return kind
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func IdentitySharesDefault(kind string, env map[string]string) bool {
	if v, ok := ConfigDirVar(kind); ok {
		_, set := env[v]
		return !set
	}
	return len(env) == 0
}

func IdentitySharesDefaultIn(kind, name string, identities []IdentityCfg) bool {
	for _, i := range identities {
		if i.Name == name {
			return i.Kind != kind || IdentitySharesDefault(kind, i.Env)
		}
	}
	return false
}

func QuotaBaseDefaultAware(kind string, identity *string, sharesDefault bool) string {
	if trimmed(identity) != "" && sharesDefault {
		return kind
	}
	return QuotaBase(kind, identity)
}

func QuotaBaseForHost(ids Identities, host, kind string, identity *string) string {
	idn := trimmed(identity)
	if idn == "" {
		return kind
	}
	found, ok := ids.IdentityForHost(host, idn)
	var shares bool
	switch {
	case ok && found.Kind != kind:
		shares = true
	case ok:
		shares = IdentitySharesDefault(kind, found.Env)
	default:
		shares = false
	}
	return QuotaBaseDefaultAware(kind, strp(idn), shares)
}

func ResolveQuotaBase(ids Identities, host, kind string, identity *string) (string, error) {
	if idn := trimmed(identity); idn != "" {
		if _, ok := ids.IdentityForHost(host, idn); !ok && !ids.HostToolsDetected(host) {
			return "", fmt.Errorf("`%s` 的身份表還沒偵測完，算不出身份 `%s` 的額度 key", host, idn)
		}
	}
	return QuotaBaseForHost(ids, host, kind, identity), nil
}

func HostOfKey(key string, hosts []string) (string, string) {
	if h, base, ok := strings.Cut(key, "/"); ok {
		for _, n := range hosts {
			if n == h {
				return h, base
			}
		}
	}
	return LocalHost, key
}

type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	mu  sync.Mutex
	ref int
}

func newKeyedLocks() *keyedLocks {
	return &keyedLocks{m: map[string]*keyedLock{}}
}

func (k *keyedLocks) Lock(key string) func() {
	k.mu.Lock()
	e := k.m[key]
	if e == nil {
		e = &keyedLock{}
		k.m[key] = e
	}
	e.ref++
	k.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		e.ref--
		if e.ref == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}

func ForEachHost(hosts []string, f func(host string)) {
	var wg sync.WaitGroup
	for _, h := range hosts {
		wg.Add(1)
		go func(h string) {
			defer gosafe.Recover("quota.ForEachHost")
			defer wg.Done()
			f(h)
		}(h)
	}
	wg.Wait()
}

type HostInfo struct {
	Name      string
	IsLocal   bool
	Connected bool
}

func PollableHosts(all []HostInfo) []string {
	var out []string
	for _, h := range all {
		if h.IsLocal || h.Connected {
			out = append(out, h.Name)
		}
	}
	return out
}
