package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fencedEntry struct {
	until     time.Time
	authority ports.HostFence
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

type AgyDeps struct {
	Fence        func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent    func(ctx context.Context, fence ports.HostFence) bool
	RunIfCurrent func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	IsLocal      func(fence ports.HostFence) bool
	Tools        interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect             func(ctx context.Context, host string) error
	Home               func(ctx context.Context, fence ports.HostFence) (string, error)
	Client             func(ctx context.Context, fence ports.HostFence) (MarkedClient, error)
	Label              func(ctx context.Context, host string) string
	Pane               MarkedPane
	LocalSh            func(script string, timeout time.Duration) (hosts.LocalRun, error)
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
	TokenPresent        func(ctx context.Context, fence ports.HostFence) *bool
	Recheck             func(ctx context.Context, host, name string)
	Errors              *AgyProbeErrors
	Backoff             *FencedCooldowns
	AuthDenied          *FencedCooldowns
	Locks               ProbeLocks
	Sleep               func(ctx context.Context, d time.Duration) error
	Now                 func() time.Time
	ProbeTimeout        time.Duration
}

func (d AgyDeps) timeout() time.Duration {
	if d.ProbeTimeout > 0 {
		return d.ProbeTimeout
	}
	return AgyProbeTimeout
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

func (d AgyDeps) paneRun(ctx context.Context, host string, fence ports.HostFence, cmd string, timeout time.Duration, what string) (MarkedRun[AgyPaneResult], error) {
	c, err := d.Client(ctx, fence)
	if err != nil {
		return MarkedRun[AgyPaneResult]{}, AgyFail("not_connected", err.Error())
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		return MarkedRun[AgyPaneResult]{}, AgyFail("pane", err.Error())
	}
	if !d.IsCurrent(ctx, fence) {
		return MarkedRun[AgyPaneResult]{}, AgyFail("superseded", fmt.Sprintf("host `%s` changed before its %s", host, what))
	}
	run, err := RunMarkedPane(ctx, d.Pane, c, home, d.Label(ctx, host), nil, cmd, timeout, AgyPaneBegin, AgyPaneDoneOf, func(s string) bool { return AgyAuthRequired(AgyAfterBegin(s)) })
	if err != nil {
		return run, AgyFail("pane", fmt.Sprintf("could not run the %s pane on %s: %v", what, host, err))
	}
	if !d.IsCurrent(ctx, fence) {
		return run, AgyFail("superseded", fmt.Sprintf("host `%s` was reconnected/reconfigured during the %s", host, what))
	}
	return run, nil
}

func (d AgyDeps) PaneProbe(ctx context.Context, host string, fence ports.HostFence, exe string, env map[string]string) ([]KeyedQuota, error) {
	run, err := d.paneRun(ctx, host, fence, AgyPaneProbeCommand(&exe, env), d.timeout(), "agy quota probe")
	if err != nil {
		return nil, err
	}
	switch run.Outcome {
	case MarkedDone:
		return AgyReadUsage(host, &run.Found.RC, run.Found.Text)
	case MarkedEarly:
		return nil, agyAuthFail
	case MarkedTimedOut:
		return nil, AgyProbeTimeoutFailure(host, int(d.timeout().Seconds()), AgyAfterBegin(run.Screen))
	}
	return nil, AgyFail("pane", "unknown pane outcome")
}

func (d AgyDeps) PaneKick(ctx context.Context, host string, fence ports.HostFence, exe string, env map[string]string, model *string) error {
	run, err := d.paneRun(ctx, host, fence, AgyPaneKickCommand(&exe, env, model), KickTimeout, "agy 7d kick-start")
	if err != nil {
		return err
	}
	switch run.Outcome {
	case MarkedDone:
		return AgyKickOutcome(false, run.Found.RC == 0, run.Found.Text)
	case MarkedEarly:
		return agyAuthFail
	case MarkedTimedOut:
		return AgyFail("timeout", fmt.Sprintf("agy 7d kick-start on %s timed out", host))
	}
	return nil
}

func (d AgyDeps) LocalKick(_ context.Context, exe string, env map[string]string, model *string) error {
	run, err := d.LocalSh(AgyKickScript(&exe, env, model), KickTimeout)
	if err != nil {
		return AgyFail("timeout", err.Error())
	}
	ok := run.Status != nil && run.Status.Success()
	return AgyKickOutcome(run.TimedOut, ok, string(run.Stdout)+string(run.Stderr))
}

func (d AgyDeps) localProbe(host string, env map[string]string, exe string) ([]KeyedQuota, error) {
	run, err := d.LocalSh(AgyProbeScript(&exe, env), d.timeout())
	if err != nil {
		return nil, AgyFail("timeout", err.Error())
	}
	return AgyReadLocalRun(host, run.TimedOut, string(run.Stdout), string(run.Stderr), int(d.timeout().Seconds()))
}

func AgyIdentityEnv(idn qm.IdentityCfg, home string) map[string]string {
	env := map[string]string{}
	for k, v := range idn.Env {
		if tools.ValidEnvName(k) {
			env[k] = config.ExpandHome(v, home)
		}
	}
	return env
}

func (d AgyDeps) IdentityProbe(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg) ([]KeyedQuota, error) {
	env := AgyIdentityEnv(idn, home)
	if d.IsLocal(fence) {
		return d.localProbe(host, env, exe)
	}
	return d.PaneProbe(ctx, host, fence, exe, env)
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
			changed = d.Errors.Set(host, &AgyProbeError{Reason: pf.Reason, Message: pf.Message, At: qm.FormatTime(d.Now())}) || changed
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
	var rows []KeyedQuota
	var err error
	if d.IsLocal(fence) {
		rows, err = d.localProbe(host, nil, exe)
	} else {
		rows, err = d.PaneProbe(ctx, host, fence, exe, nil)
	}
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
	_, ok, fail := d.RefreshFenced(ctx, host)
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
			d.Store.Forget(qm.QuotaKey(host, base))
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
	rows, err := d.IdentityProbe(ctx, host, fence, exe, home, qm.IdentityCfg{Name: idn.Name, Kind: idn.Kind, Env: idn.Env})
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
	switch IdentityFailPlanOf(pf.Auth) {
	case IdentityMarkLoggedOut:
		slog.Info("agy identity probe reports authentication required; marking it logged out", "host", host, "identity", idn.Name)
		if d.RecordIdentityLogin(ctx, host, idn.Name, fence, false) {
			d.EmitHostChanged(ctx, fence)
		}
		d.Backoff.Remove(backoffKey)
	case IdentityCooldown:
		slog.Debug("agy identity quota probe failed; keeping the last reading", "host", host, "identity", idn.Name, "reason", err)
		d.Backoff.Note(backoffKey, fence, AgyRetryAfterFailure)
	}
	return true
}

func (d AgyDeps) noteFailure(ctx context.Context, host string, fence ports.HostFence) {
	key := qm.QuotaKey(host, "agy")
	_, _ = d.RunIfCurrent(ctx, fence, func(context.Context) error {
		d.Backoff.Note(key, fence, AgyRetryAfterFailure)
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
			slog.Warn("agy quota refresh failed; keeping the last reading", "host", host, "error", err, "retry_in_s", int(AgyRetryAfterFailure.Seconds()))
		case got != nil && !*got:
			slog.Debug("agy not installed; agy quota stays null", "host", host)
		}
		d.RefreshIdentities(ctx, host)
	})
}

func (d AgyDeps) LoginWatchOnce(ctx context.Context, host string) {
	installed, li, ok := d.agyState(host)
	if !ok || !installed || li == nil {
		return
	}
	f, err := d.Fence(ctx, host)
	if err != nil || f == nil {
		return
	}
	key := qm.QuotaKey(host, "agy")
	var perr error
	switch {
	case !*li:
		if d.AuthDenied.Active(key, *f) {
			return
		}
		if p := d.TokenPresent(ctx, *f); p == nil || !*p {
			return
		}
		_, perr = d.refreshGated(ctx, host)
	default:
		if _, has := d.Store.Get(key); has {
			return
		}
		_, perr = d.RefreshIfDue(ctx, host)
	}
	if perr != nil {
		slog.Warn("agy quota probe after login failed", "host", host, "error", perr)
	}
}

func (d AgyDeps) RecheckIdentities(ctx context.Context, hosts []string) {
	for _, host := range hosts {
		var ids []Identity
		for _, i := range d.Identities(ctx, host) {
			if !qm.IdentitySharesDefault(i.Kind, i.Env) {
				ids = append(ids, Identity{Name: i.Name, Kind: i.Kind})
			}
		}
		for _, name := range AgyIdentityNames(ids) {
			d.Recheck(ctx, host, name)
		}
	}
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
	every(ctx, 0, qm.AgyPoll, func() { d.PollOnce(ctx, hosts(ctx)) })
}

func (d AgyDeps) RunLoginWatcher(ctx context.Context, hosts func(ctx context.Context) []string) {
	every(ctx, AgyLoginWatch, AgyLoginWatch, func() {
		for _, h := range hosts(ctx) {
			d.LoginWatchOnce(ctx, h)
		}
	})
}

func (d AgyDeps) RunIdentityPoller(ctx context.Context, hosts func(ctx context.Context) []string) {
	every(ctx, AgyIdentityRecheck, AgyIdentityRecheck, func() { d.RecheckIdentities(ctx, hosts(ctx)) })
}
