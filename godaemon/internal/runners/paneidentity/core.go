package paneidentity

import (
	"fmt"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const probeSep = "\x01"

func PsCmd(pid int64) string {
	return fmt.Sprintf("ps eww -p %d 2>/dev/null", pid)
}

func isEnvKey(k string) bool {
	if k == "" || !(k[0] >= 'A' && k[0] <= 'Z' || k[0] == '_') {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func ParsePsEnv(out string) map[string]string {
	env := map[string]string{}
	for _, tok := range strings.Fields(out) {
		k, v, ok := strings.Cut(tok, "=")
		if ok && isEnvKey(k) {
			env[k] = v
		}
	}
	return env
}

func NormDir(dir string) string {
	d := strings.TrimSpace(dir)
	if strings.HasPrefix(d, "/private/") {
		d = d[len("/private"):]
	}
	d = strings.TrimRight(d, "/")
	if d == "" {
		return "/"
	}
	return d
}

func IdentityNamed(identities []config.IdentityCfg, kind, varName, home, dir string) (string, bool) {
	want := NormDir(dir)
	for _, i := range identities {
		if i.Kind != kind {
			continue
		}
		if d, ok := i.Env[varName]; ok && NormDir(config.ExpandHome(d, home)) == want {
			return i.Name, true
		}
	}
	return "", false
}

func defaultDir(kind string) (string, bool) {
	switch kind {
	case "claude":
		return "~/.claude", true
	case "codex":
		return "~/.codex", true
	case "agy":
		return "~", true
	case "muse":
		return "~/.config", true
	}
	return "", false
}

func ChildIdentity(identities []config.IdentityCfg, kind, varName, home string, dir *string) (string, bool) {
	if dir != nil {
		if name, ok := IdentityNamed(identities, kind, varName, home, *dir); ok {
			return name, true
		}
		def, ok := defaultDir(kind)
		if !ok || NormDir(config.ExpandHome(def, home)) != NormDir(*dir) {
			return "", false
		}
	}
	for _, i := range identities {
		if _, overrides := i.Env[varName]; i.Kind == kind && !overrides {
			return i.Name, true
		}
	}
	return "", true
}

type Probes struct {
	mu       sync.Mutex
	done     map[string]struct{}
	inFlight map[string]uint64
	next     uint64
}

func NewProbes() *Probes {
	return &Probes{done: map[string]struct{}{}, inFlight: map[string]uint64{}, next: 1}
}

func ProbeKey(host, botID, paneID string) string {
	return host + probeSep + botID + probeSep + paneID
}

func (p *Probes) Due(host, botID, paneID string) bool {
	key := ProbeKey(host, botID, paneID)
	p.mu.Lock()
	defer p.mu.Unlock()
	_, done := p.done[key]
	_, busy := p.inFlight[key]
	return !done && !busy
}

func (p *Probes) Begin(host, botID, paneID string) (uint64, bool) {
	key := ProbeKey(host, botID, paneID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, done := p.done[key]; done {
		return 0, false
	}
	if _, busy := p.inFlight[key]; busy {
		return 0, false
	}
	token := p.next
	p.next++
	p.inFlight[key] = token
	return token, true
}

func (p *Probes) Mark(host, botID, paneID string, token uint64) bool {
	key := ProbeKey(host, botID, paneID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if got, ok := p.inFlight[key]; !ok || got != token {
		return false
	}
	delete(p.inFlight, key)
	p.done[key] = struct{}{}
	return true
}

func (p *Probes) Release(host, botID, paneID string, token uint64) {
	key := ProbeKey(host, botID, paneID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if got, ok := p.inFlight[key]; ok && got == token {
		delete(p.inFlight, key)
	}
}

func (p *Probes) Reset(host, botID, paneID string) {
	key := ProbeKey(host, botID, paneID)
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.done, key)
	delete(p.inFlight, key)
}

func (p *Probes) ResetHost(host string) {
	prefix := host + probeSep
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range p.done {
		if strings.HasPrefix(key, prefix) {
			delete(p.done, key)
		}
	}
	for key := range p.inFlight {
		if strings.HasPrefix(key, prefix) {
			delete(p.inFlight, key)
		}
	}
}

func probeBot(key string) (string, bool) {
	parts := strings.Split(key, probeSep)
	if len(parts) < 2 {
		return "", false
	}
	return parts[1], true
}

func (p *Probes) RetainBots(live []string) {
	keep := make(map[string]struct{}, len(live))
	for _, id := range live {
		keep[id] = struct{}{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range p.done {
		if bot, ok := probeBot(key); !ok || !has(keep, bot) {
			delete(p.done, key)
		}
	}
	for key := range p.inFlight {
		if bot, ok := probeBot(key); !ok || !has(keep, bot) {
			delete(p.inFlight, key)
		}
	}
}

func has(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}
