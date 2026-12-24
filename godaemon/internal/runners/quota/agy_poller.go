package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fencedEntry struct {
	until     time.Time
	authority ports.HostFence
	failures  int
}

type FencedCooldowns struct {
	mu  sync.Mutex
	m   map[string]fencedEntry
	now func() time.Time
}

func NewFencedCooldowns(now func() time.Time) *FencedCooldowns {
	if now == nil {
		now = time.Now
	}
	return &FencedCooldowns{m: map[string]fencedEntry{}, now: now}
}

func (c *FencedCooldowns) Active(key string, fence ports.HostFence) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return false
	}
	if !e.authority.SameAuthority(fence) {
		delete(c.m, key)
		return false
	}
	return e.until.After(c.now())
}

func (c *FencedCooldowns) Note(key string, fence ports.HostFence, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = fencedEntry{until: c.now().Add(d), authority: fence}
}

func (c *FencedCooldowns) NoteFailure(key string, fence ports.HostFence, capDur time.Duration) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	failures := 0
	if e, ok := c.m[key]; ok && e.authority.SameAuthority(fence) {
		failures = e.failures
	}
	failures++
	d := growingDelay(failures, capDur)
	c.m[key] = fencedEntry{until: c.now().Add(d), authority: fence, failures: failures}
	return d
}

func (c *FencedCooldowns) Clear(key string, fence ports.HostFence) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[key]; ok && e.authority.SameAuthority(fence) {
		delete(c.m, key)
	}
}

func (c *FencedCooldowns) Remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, key)
}

type AgyRefreshFail struct {
	Err        error
	Superseded bool
}

func (f *AgyRefreshFail) Error() string { return f.Err.Error() }
func (f *AgyRefreshFail) Unwrap() error { return f.Err }

type AgyIdentityProber interface {
	IdentityProbe(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg) ([]KeyedQuota, error)
}

type AgyDeps struct {
	Fence        func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent    func(ctx context.Context, fence ports.HostFence) bool
	RunIfCurrent func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Tools        interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect             func(ctx context.Context, host string) error
	Home               func(ctx context.Context, fence ports.HostFence) (string, error)
	Probes             AgyIdentityProber
	Identities         func(ctx context.Context, host string) []tools.Identity
	KindDisabled       func(ctx context.Context, host string) bool
	DisabledIdentities func(ctx context.Context, host string) []string
	Store              interface {
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
		Get(key string) (qm.Quota, bool)
		Forget(key string)
	}
	SetLoggedInQuiet    func(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool
	RecordIdentityLogin func(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool
	EmitHostChanged     func(ctx context.Context, fence ports.HostFence)
	Errors              *quotaagy.ProbeErrors
	Backoff             *FencedCooldowns
	AuthDenied          *FencedCooldowns
	Locks               ProbeLocks
	Sleep               func(ctx context.Context, d time.Duration) error
	Now                 func() time.Time
}

func (d AgyDeps) sleep(ctx context.Context, dur time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	return sleepCtx(ctx, dur)
}

func (d AgyDeps) cachedPath(host string) (string, bool) {
	ht, ok := d.Tools.Snapshot(host)
	if !ok {
		return "", false
	}
	t, ok := ht.Tools["agy"]
	if !ok || t.Path == nil {
		return "", false
	}
	return *t.Path, true
}

func (d AgyDeps) agyState(host string) (installed bool, loggedIn *bool, ok bool) {
	ht, has := d.Tools.Snapshot(host)
	if !has {
		return false, nil, false
	}
	t, has := ht.Tools["agy"]
	if !has {
		return false, nil, false
	}
	return t.Installed, t.LoggedIn, true
}

func (d AgyDeps) RecordProbeResult(ctx context.Context, host string, fence ports.HostFence, result error) {
	key := qm.QuotaKey(host, "agy")
	changed := false
	_, _ = d.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		var pf ProbeFail
		switch {
		case result == nil:
			d.AuthDenied.Remove(key)
			changed = d.Errors.Set(host, nil) || changed
			changed = d.SetLoggedInQuiet(ctx, host, fence, true) || changed
		case errors.As(result, &pf) && pf.Auth:
			d.AuthDenied.Note(key, fence, AgyAuthDeniedCooldown)
			changed = d.Errors.Set(host, nil) || changed
			changed = d.SetLoggedInQuiet(ctx, host, fence, false) || changed
		case errors.As(result, &pf):
			changed = d.Errors.Set(host, &quotaagy.ProbeError{Reason: pf.Reason, Message: pf.Message, At: qm.FormatTime(d.Now())}) || changed
		}
		return nil
	})
	if changed {
		d.EmitHostChanged(ctx, fence)
	}
}

func (d AgyDeps) refreshWithFence(ctx context.Context, host string, fence ports.HostFence) (bool, *AgyRefreshFail) {
	_, cached := d.Tools.Snapshot(host)
	slog.Debug("agy quota refresh started", "host", host, "cached", cached)
	if !cached {
		slog.Info("agy quota refresh: no cached tools for this host; running detection", "host", host)
		retries := 0
	detect:
		for {
			err := d.Detect(ctx, host)
			_, has := d.Tools.Snapshot(host)
			switch {
			case err == nil:
				break detect
			case errors.Is(err, tools.ErrSuperseded):
				switch SupersededNextStep(retries, has) {
				case SupersededReuse:
					slog.Info("agy quota refresh: a concurrent detection published first; reusing its cached tools", "host", host)
					break detect
				case SupersededRetry:
					retries++
					slog.Info("agy quota refresh: detection superseded before its tools were published; retrying shortly", "host", host, "attempt", retries, "retry_in_s", int(AgySupersededRetryAfter.Seconds()))
					if serr := d.sleep(ctx, AgySupersededRetryAfter); serr != nil {
						return false, &AgyRefreshFail{Err: serr}
					}
				case SupersededGiveUp:
					return false, &AgyRefreshFail{Err: err, Superseded: true}
				}
			default:
				return false, &AgyRefreshFail{Err: err}
			}
		}
	}
	if !d.IsCurrent(ctx, fence) {
		return false, &AgyRefreshFail{Err: fmt.Errorf("host `%s` changed before its agy quota probe", host), Superseded: true}
	}
	exe, ok := d.cachedPath(host)
	if !ok {
		return false, nil
	}
	rows, err := d.Probes.IdentityProbe(ctx, host, fence, exe, "", qm.IdentityCfg{Kind: "agy"})
	if err != nil {
		var pf ProbeFail
		_ = errors.As(err, &pf)
		superseded := !pf.Auth && pf.Reason == "superseded"
		if !superseded {
			d.RecordProbeResult(ctx, host, fence, err)
		}
		msg := pf.Message
		if pf.Auth {
			msg = fmt.Sprintf("agy on %s is not logged in (`agy -p /usage` printed `Authentication required`)", host)
		}
		return false, &AgyRefreshFail{Err: errors.New(msg), Superseded: superseded}
	}
	for _, r := range rows {
		if err := d.Store.SetFenced(host, r.Key, r.Quota, qmFence(fence)); err != nil {
			return false, &AgyRefreshFail{Err: err, Superseded: true}
		}
	}
	d.RecordProbeResult(ctx, host, fence, nil)
	return true, nil
}

func (d AgyDeps) RefreshFenced(ctx context.Context, host string) (*ports.HostFence, bool, *AgyRefreshFail) {
	defer d.Locks.Lock(host + "#agy")()
	f, err := d.Fence(ctx, host)
	if err != nil {
		return nil, false, &AgyRefreshFail{Err: err}
	}
	if f == nil {
		return nil, false, &AgyRefreshFail{Err: fmt.Errorf("unknown host `%s`", host)}
	}
	ok, fail := d.refreshWithFence(ctx, host, *f)
	return f, ok, fail
}

func (d AgyDeps) RefreshAgy(ctx context.Context, host string) (bool, error) {
	fence, ok, fail := d.RefreshFenced(ctx, host)
	if fail == nil && fence != nil {
		d.clearBackoff(ctx, host, *fence)
	}
	d.RefreshIdentities(ctx, host)
	if fail != nil {
		return false, fail.Err
	}
	return ok, nil
}

func (d AgyDeps) RefreshIdentities(ctx context.Context, host string) {
	defer d.Locks.Lock(host + "#agy")()
	f, err := d.Fence(ctx, host)
	if err != nil || f == nil {
		return
	}
	fence := *f
	if d.KindDisabled(ctx, host) {
		return
	}
	exe, ok := d.cachedPath(host)
	if !ok {
		return
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		return
	}
	off := map[string]bool{}
	for _, n := range d.DisabledIdentities(ctx, host) {
		off[n] = true
	}
	ht, _ := d.Tools.Snapshot(host)
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "agy" {
			continue
		}
		if !d.IsCurrent(ctx, fence) {
			return
		}
		if off[idn.Name] {
			continue
		}
		shares := qm.IdentitySharesDefault("agy", idn.Env)
		if shares {
			continue
		}
		name := idn.Name
		base := qm.QuotaBaseDefaultAware("agy", &name, shares)
		if info, ok := ht.Identities[name]; ok && info.LoggedIn != nil && !*info.LoggedIn {
			if _, held := d.Store.Get(qm.QuotaKey(host, base)); held {
				d.Store.Forget(qm.QuotaKey(host, base))
			}
			continue
		}
		backoffKey := host + "#" + base
		if d.Backoff.Active(backoffKey, fence) {
			continue
		}
		if !d.probeIdentity(ctx, host, fence, exe, home, idn, base, backoffKey) {
			return
		}
	}
}

func (d AgyDeps) OnIdentityLoggedIn(ctx context.Context, host, name string) {
	defer d.Locks.Lock(host + "#agy")()
	f, err := d.Fence(ctx, host)
	if err != nil || f == nil {
		return
	}
	fence := *f
	if d.KindDisabled(ctx, host) {
		return
	}
	for _, n := range d.DisabledIdentities(ctx, host) {
		if n == name {
			return
		}
	}
	exe, ok := d.cachedPath(host)
	if !ok {
		return
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		return
	}
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "agy" || idn.Name != name {
			continue
		}
		shares := qm.IdentitySharesDefault("agy", idn.Env)
		if shares {
			return
		}
		base := qm.QuotaBaseDefaultAware("agy", &name, shares)
		backoffKey := host + "#" + base
		d.Backoff.Clear(backoffKey, fence)
		d.probeIdentity(ctx, host, fence, exe, home, idn, base, backoffKey)
		return
	}
}

func (d AgyDeps) probeIdentity(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn tools.Identity, base, backoffKey string) bool {
	rows, err := d.Probes.IdentityProbe(ctx, host, fence, exe, home, qm.IdentityCfg{Name: idn.Name, Kind: idn.Kind, Env: idn.Env})
	if err == nil {
		if len(rows) > 0 {
			if d.Store.SetFenced(host, base, rows[0].Quota, qmFence(fence)) != nil {
				return false
			}
		}
		d.Backoff.Remove(backoffKey)
		return true
	}
	var pf ProbeFail
	_ = errors.As(err, &pf)
	if IsSuperseded(err) || (!pf.Auth && pf.Reason == "superseded") {
		return false
	}
	switch IdentityFailPlanOf(pf.Auth) {
	case IdentityMarkLoggedOut:
		slog.Info("agy identity probe reports authentication required; marking it logged out", "host", host, "identity", idn.Name)
		if d.RecordIdentityLogin(ctx, host, idn.Name, fence, false) {
			d.EmitHostChanged(ctx, fence)
		}
		d.Backoff.Remove(backoffKey)
	case IdentityCooldown:
		retryAfter := d.Backoff.NoteFailure(backoffKey, fence, AgyRetryAfterFailure)
		slog.Debug("agy identity quota probe failed; keeping the last reading", "host", host, "identity", idn.Name, "reason", err, "retry_in_s", int(retryAfter.Seconds()))
	}
	return true
}

func (d AgyDeps) noteFailure(ctx context.Context, host string, fence ports.HostFence) {
	key := qm.QuotaKey(host, "agy")
	_, _ = d.RunIfCurrent(ctx, fence, func(context.Context) error {
		d.Backoff.NoteFailure(key, fence, AgyRetryAfterFailure)
		return nil
	})
}

func (d AgyDeps) clearBackoff(ctx context.Context, host string, fence ports.HostFence) {
	key := qm.QuotaKey(host, "agy")
	_, _ = d.RunIfCurrent(ctx, fence, func(context.Context) error {
		d.Backoff.Clear(key, fence)
		return nil
	})
}

func (d AgyDeps) RefreshIfDue(ctx context.Context, host string) (*bool, error) {
	if installed, li, ok := d.agyState(host); ok && installed && li != nil && !*li {
		return nil, nil
	}
	return d.refreshGated(ctx, host)
}

func (d AgyDeps) refreshGated(ctx context.Context, host string) (*bool, error) {
	key := qm.QuotaKey(host, "agy")
	cur, err := d.Fence(ctx, host)
	if err != nil || cur == nil {
		return nil, nil
	}
	if d.Backoff.Active(key, *cur) {
		return nil, nil
	}
	fence, ok, fail := d.RefreshFenced(ctx, host)
	if fail == nil {
		if fence != nil {
			d.clearBackoff(ctx, host, *fence)
		}
		return &ok, nil
	}
	if fence != nil && AgyStartsBackoff(fail.Superseded) {
		d.noteFailure(ctx, host, *fence)
	}
	return nil, fail.Err
}

func (d AgyDeps) PollOnce(ctx context.Context, hosts []string) {
	qm.ForEachHost(hosts, func(host string) {
		got, err := d.RefreshIfDue(ctx, host)
		switch {
		case err != nil && errors.Is(err, tools.ErrSuperseded):
			slog.Info("agy quota refresh superseded by a host reconnect or a newer detection; retrying on the next poll", "host", host, "error", err)
		case err != nil:
			slog.Warn("agy quota refresh failed; keeping the last reading", "host", host, "error", err)
		case got != nil && !*got:
			slog.Debug("agy not installed; agy quota stays null", "host", host)
		}
		d.RefreshIdentities(ctx, host)
	})
}

type AgyLoginRefresh struct{ Deps AgyDeps }

var (
	_ AgyRefresh   = AgyLoginRefresh{}
	_ AgyToolState = AgyLoginRefresh{}
)

func (r AgyLoginRefresh) AgyState(_ context.Context, host string) (bool, *bool, bool) {
	return r.Deps.agyState(host)
}

func (r AgyLoginRefresh) AuthDeniedActive(key string, fence ports.HostFence) bool {
	return r.Deps.AuthDenied.Active(key, fence)
}

func (r AgyLoginRefresh) QuotaPresent(key string) bool {
	_, ok := r.Deps.Store.Get(key)
	return ok
}

func (r AgyLoginRefresh) RefreshGated(ctx context.Context, host string) error {
	_, err := r.Deps.refreshGated(ctx, host)
	return err
}

func (r AgyLoginRefresh) RefreshIfDue(ctx context.Context, host string) error {
	_, err := r.Deps.RefreshIfDue(ctx, host)
	return err
}

func every(ctx context.Context, first, period time.Duration, fn func()) {
	if sleepCtx(ctx, first) != nil {
		return
	}
	for {
		fn()
		if sleepCtx(ctx, period) != nil {
			return
		}
	}
}

func (d AgyDeps) Run(ctx context.Context, hosts func(ctx context.Context) []string) {
	last := map[string]time.Time{}
	every(ctx, 0, quotaagy.AgyPoll, func() { d.PollOnce(ctx, AgyDueHosts(hosts(ctx), last, d.Now())) })
}

func AgyDueHosts(all []string, last map[string]time.Time, now time.Time) []string {
	due := make([]string, 0, len(all))
	for _, h := range all {
		if h == hosts.LocalHost {
			due = append(due, h)
			continue
		}
		if at, ok := last[h]; ok && now.Sub(at) < quotaagy.AgyRemotePoll {
			continue
		}
		last[h] = now
		due = append(due, h)
	}
	return due
}
