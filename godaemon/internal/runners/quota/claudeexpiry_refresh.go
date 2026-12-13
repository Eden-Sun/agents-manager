package quota

import (
	"context"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const expiryRemoteExecTimeout = 10 * time.Second

type HostFences interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type LoginExpiryPush interface {
	Spawn(ctx context.Context, host, account, stage string, expiresAtMS int64)
	Clear(ctx context.Context, host, account string)
}

type HostChangedEmitter interface {
	EmitHostChanged(ctx context.Context, fence ports.HostFence) bool
}

type ExpiryDeps struct {
	Fences       HostFences
	FS           ports.LocalFS
	Exec         ports.HostExecPort
	Clock        ports.Clock
	KindDisabled func(ctx context.Context, host string) bool
	Dirs         func(ctx context.Context, host, home string) map[string]string
	Detected     func(host string) map[string]int64
	Push         LoginExpiryPush
	Emit         HostChangedEmitter
}

type hostExpiryCache struct {
	accounts  map[string]AccountCredCache
	checked   bool
	checkedAt ports.MonoTime
}

type LoginExpiry struct {
	d      ExpiryDeps
	mu     sync.Mutex
	caches map[string]*hostExpiryCache
	states map[string]map[string]int64
	goos   string
}

func NewLoginExpiry(d ExpiryDeps) *LoginExpiry {
	return &LoginExpiry{d: d, caches: map[string]*hostExpiryCache{}, states: map[string]map[string]int64{}, goos: runtime.GOOS}
}

func pollInterval(host string) time.Duration {
	if host == hosts.LocalHost {
		return ExpiryPollLocal
	}
	return ExpiryPollRemote
}

func (l *LoginExpiry) cacheLocked(host string) *hostExpiryCache {
	c, ok := l.caches[host]
	if !ok {
		c = &hostExpiryCache{}
		l.caches[host] = c
	}
	return c
}

func (l *LoginExpiry) touch(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.cacheLocked(host)
	c.checked = true
	c.checkedAt = l.d.Clock.MonoNow()
}

func (l *LoginExpiry) InvalidateHost(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.caches, host)
}

func (l *LoginExpiry) RefreshHostIfDue(ctx context.Context, host string) {
	l.mu.Lock()
	c := l.cacheLocked(host)
	due := !c.checked || l.d.Clock.Since(c.checkedAt) >= pollInterval(host)
	if due {
		c.checked = true
		c.checkedAt = l.d.Clock.MonoNow()
	}
	l.mu.Unlock()
	if due {
		l.refresh(ctx, host, false)
	}
}

func (l *LoginExpiry) RefreshHostOnProbe(ctx context.Context, host string) {
	l.touch(host)
	l.refresh(ctx, host, false)
}

func (l *LoginExpiry) RefreshHost(ctx context.Context, host string) {
	l.touch(host)
	l.refresh(ctx, host, true)
}

func (l *LoginExpiry) Expiries(host string) map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int64, len(l.states[host]))
	for k, v := range l.states[host] {
		out[k] = v
	}
	return out
}

func (l *LoginExpiry) cachedAccounts(host string) map[string]AccountCredCache {
	l.mu.Lock()
	defer l.mu.Unlock()
	src := l.cacheLocked(host).accounts
	out := make(map[string]AccountCredCache, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (l *LoginExpiry) storeAccounts(host string, accounts map[string]AccountCredCache) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.cacheLocked(host)
	c.accounts = accounts
	c.checked = true
	c.checkedAt = l.d.Clock.MonoNow()
}

func (l *LoginExpiry) localMtime(ctx context.Context, dir string) (string, bool) {
	st, err := l.d.FS.Stat(ctx, filepath.Join(dir, ".credentials.json"))
	if err != nil {
		return "", false
	}
	t := st.ModTime()
	if t.Before(time.Unix(0, 0)) {
		return "", false
	}
	return strconv.FormatInt(t.UnixNano(), 10), true
}

func (l *LoginExpiry) readRemote(ctx context.Context, fence ports.HostFence, dirs map[string]string, prev map[string]AccountCredCache, force bool) (map[string]AccountCredCache, bool) {
	if len(dirs) == 0 {
		return map[string]AccountCredCache{}, true
	}
	script := BuildRemoteBatchScript(dirs, prev, force)
	execCtx, cancel := context.WithTimeout(ctx, expiryRemoteExecTimeout)
	defer cancel()
	res, err := l.d.Exec.Exec(execCtx, fence, script, nil)
	if err != nil || res.ExitCode != 0 {
		return nil, false
	}
	return ParseRemoteBatchOutput(res.Stdout, dirs, prev)
}

func (l *LoginExpiry) refresh(ctx context.Context, host string, force bool) {
	if l.d.KindDisabled != nil && l.d.KindDisabled(ctx, host) {
		return
	}
	fence, err := l.d.Fences.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	home, err := l.d.Fences.Home(ctx, *fence)
	if err != nil {
		return
	}
	if cur, err := l.d.Fences.IsCurrent(ctx, *fence); err != nil || !cur {
		return
	}
	dirs := l.d.Dirs(ctx, host, home)
	prev := l.cachedAccounts(host)

	var next map[string]AccountCredCache
	if host == hosts.LocalHost {
		next, _ = CollectLocalAccounts(dirs, prev, force,
			func(dir string) (string, bool) { return l.localMtime(ctx, dir) },
			func(dir string) (int64, bool) {
				if !credentialsFileIsLiveSource(l.goos) {
					return 0, false
				}
				return ReadLocalExpiry(ctx, l.d.FS, dir)
			})
	} else {
		var ok bool
		next, ok = l.readRemote(ctx, *fence, dirs, prev, force)
		if !ok {
			return
		}
	}

	if cur, err := l.d.Fences.IsCurrent(ctx, *fence); err != nil || !cur {
		return
	}
	l.storeAccounts(host, next)
	merged := MergeExpiries(ExpiriesFromCache(next), l.d.Detected(host))
	l.apply(ctx, host, *fence, merged)
}

func (l *LoginExpiry) apply(ctx context.Context, host string, fence ports.HostFence, next map[string]int64) {
	if cur, err := l.d.Fences.IsCurrent(ctx, fence); err != nil || !cur {
		return
	}
	nowMS := l.d.Clock.NowUnixMS()
	for account, expiresAt := range next {
		if stage, ok := ExpiryStageOf(expiresAt, nowMS); ok {
			l.d.Push.Spawn(ctx, host, account, stage.String(), expiresAt)
		} else {
			l.d.Push.Clear(ctx, host, account)
		}
	}

	var gone []string
	l.mu.Lock()
	prev := l.states[host]
	for account := range prev {
		if _, ok := next[account]; !ok {
			gone = append(gone, account)
		}
	}
	changed := !sameExpiries(prev, next)
	if changed {
		if len(next) == 0 {
			delete(l.states, host)
		} else {
			cp := make(map[string]int64, len(next))
			for k, v := range next {
				cp[k] = v
			}
			l.states[host] = cp
		}
	}
	l.mu.Unlock()

	for _, account := range gone {
		l.d.Push.Clear(ctx, host, account)
	}
	if changed {
		l.d.Emit.EmitHostChanged(ctx, fence)
	}
}

func sameExpiries(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
