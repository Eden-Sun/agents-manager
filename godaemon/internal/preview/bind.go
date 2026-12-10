package preview

import (
	"net/netip"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	Loopback       = "127.0.0.1"
	RecheckEveryMS = 60_000
)

func dueAfter(last *string, now string, everyMS int64) bool {
	if last == nil {
		return true
	}
	l, ok := rstime.ParseRFC3339(strings.TrimSpace(*last))
	if !ok {
		return true
	}
	n, ok := rstime.ParseRFC3339(strings.TrimSpace(now))
	if !ok {
		return true
	}
	ls, ln := l.Split()
	ns, nn := n.Split()
	diff := ((ns-ls)*1_000_000_000 + int64(nn-ln)) / 1_000_000
	return diff >= everyMS
}

type Rechecks struct {
	mu    sync.Mutex
	every int64
	last  map[string]string
}

func NewRechecks(everyMS int64) *Rechecks {
	return &Rechecks{every: everyMS, last: map[string]string{}}
}

func (r *Rechecks) Take(botID, now string) bool {
	return r.takeAfter(botID, now, r.every)
}

func (r *Rechecks) takeAfter(botID, now string, everyMS int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	var last *string
	if v, ok := r.last[botID]; ok {
		last = &v
	}
	if !dueAfter(last, now, everyMS) {
		return false
	}
	r.last[botID] = now
	return true
}

func (r *Rechecks) Forget(botID string) {
	r.mu.Lock()
	delete(r.last, botID)
	r.mu.Unlock()
}

func HostFlag(kind string) (string, bool) {
	switch kind {
	case "vite":
		return "--host", true
	case "next":
		return "-H", true
	}
	return "", false
}

func PinDevCommand(cmd, kind string) string {
	if flag, ok := HostFlag(kind); ok {
		return cmd + " -- " + flag + " " + Loopback
	}
	return cmd
}

type Listener struct {
	Addr string
	Port uint16
}

func ParseListeners(out string) []Listener {
	var found []Listener
	for _, line := range rustLines(out) {
		rest, ok := strings.CutPrefix(line, "n")
		if !ok {
			continue
		}
		rest = strings.TrimFunc(rest, isRustWhitespace)
		i := strings.LastIndex(rest, ":")
		if i < 0 {
			continue
		}
		port, ok := parseU16(strings.TrimFunc(rest[i+1:], isRustWhitespace))
		if !ok {
			continue
		}
		addr := strings.TrimFunc(rest[:i], isRustWhitespace)
		if addr == "" {
			continue
		}
		found = append(found, Listener{Addr: addr, Port: port})
	}
	return found
}

func IsLoopback(addr string) bool {
	a := strings.TrimFunc(addr, isRustWhitespace)
	if a == "localhost" {
		return true
	}
	if strings.HasPrefix(a, "[") && strings.HasSuffix(a, "]") && len(a) >= 2 {
		a = a[1 : len(a)-1]
	}
	if i := strings.Index(a, "%"); i >= 0 {
		a = a[:i]
	}
	ip, err := netip.ParseAddr(a)
	if err != nil || ip.Zone() != "" {
		return false
	}
	if ip.Is4In6() {
		return false
	}
	return ip.IsLoopback()
}

func ExposedAddr(ls []Listener) (string, bool) {
	for _, l := range ls {
		if !IsLoopback(l.Addr) {
			return l.Addr, true
		}
	}
	return "", false
}
