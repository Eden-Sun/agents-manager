package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type claudeSplit struct {
	auth, usage string
	exit        int
}

func RunClaudeProbePane(ctx context.Context, m MarkedPane, c ProbePane, cwd, label string, env map[string]string, cmd string, timeout time.Duration) (string, string, int, *string, error) {
	r, err := RunMarkedPane(ctx, m, c, cwd, label, env, cmd, timeout, qm.ClaudeAuthBegin, func(s string) (claudeSplit, bool) {
		a, u, ok := qm.SplitClaudeProbeOutput(s)
		exit, _ := qm.ClaudeProbeExitCode(s)
		return claudeSplit{a, u, exit}, ok
	}, func(string) bool { return false })
	if err != nil {
		return "", "", -1, nil, err
	}
	if r.Kind == MarkedDone {
		return r.Value.auth, r.Value.usage, r.Value.exit, nil, nil
	}
	return "", "", -1, &r.Screen, nil
}

func ClaudeProbeLabel(account *string) string {
	if account != nil && *account != "" {
		return qm.ClaudeProbeLabel + "-" + *account
	}
	return qm.ClaudeProbeLabel
}

type ClaudeProbeOutcome struct {
	LoggedIn   *bool
	Email      *string
	Plan       *string
	Quota      *qm.Quota
	UsageError string
	ExpirySet  bool
	ExpiresAt  *int64
}

var (
	ErrClaudeUnknownAccount = errors.New("unknown claude account")
	ErrClaudeNotInstalled   = errors.New("claude is not installed")
)

type ClaudeDeps struct {
	Fence     func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent func(ctx context.Context, fence ports.HostFence) bool
	Home      func(ctx context.Context, fence ports.HostFence) (string, error)
	Cwd       func(host, home string) string
	Tools     interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect         func(ctx context.Context, host string) error
	Identities     func(ctx context.Context, host string) []tools.Identity
	Live           func(ctx context.Context, host string) map[string]struct{}
	Disabled       func(ctx context.Context, host string) []string
	KindDisabled   func(ctx context.Context, host string) bool
	UnnamedRunning func(ctx context.Context, host string) bool
	Client         func(ctx context.Context, fence ports.HostFence) (ProbePane, error)
	Label          func(ctx context.Context, host string, account *string) string
	Pane           MarkedPane
	Store          interface {
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
		Get(key string) (qm.Quota, bool)
		KeysWithSource(source string) map[string]struct{}
	}
	Record          func(ctx context.Context, host, name string, o ClaudeProbeOutcome, fence ports.HostFence) bool
	EmitHostChanged func(ctx context.Context, fence ports.HostFence)
	RefreshOnProbe  func(ctx context.Context, host string)
	RefreshIfDue    func(ctx context.Context, host string)
	Locks           ProbeLocks
	State           *ClaudeProbeState
	Rules           ClaudeRuleStore
	QuotaCfg        func(ctx context.Context) config.QuotaCfg
	Now             func() time.Time
}

func (d ClaudeDeps) superseded(ctx context.Context, fence ports.HostFence, format, host string) error {
	if d.IsCurrent(ctx, fence) {
		return nil
	}
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, host), qm.ErrStaleFence)
}

func (d ClaudeDeps) RefreshAccount(ctx context.Context, host, home, baseKey string, account *string, env map[string]string, withUsage bool, fence ports.HostFence) (*ClaudeProbeOutcome, error) {
	if err := d.superseded(ctx, fence, "host `%s` was superseded before the Claude probe started", host); err != nil {
		return nil, err
	}
	if _, ok := d.Tools.Snapshot(host); !ok {
		if err := d.Detect(ctx, host); err != nil {
			return nil, err
		}
	}
	if err := d.superseded(ctx, fence, "host `%s` was superseded during Claude tool detection", host); err != nil {
		return nil, err
	}
	ht, _ := d.Tools.Snapshot(host)
	t, ok := ht.Tools["claude"]
	if !ok || t.Path == nil {
		return nil, nil
	}
	c, err := d.Client(ctx, fence)
	if err != nil {
		return nil, err
	}
	if err := d.superseded(ctx, fence, "host `%s` was superseded before the Claude probe started", host); err != nil {
		return nil, err
	}
	cmd := ClaudeProbeCommand(*t.Path, env, withUsage)
	auth, usage, usageExit, timedOut, err := RunClaudeProbePane(ctx, d.Pane, c, d.Cwd(host, home), d.Label(ctx, host, account), env, cmd, qm.ClaudeProbeTimeout)
	if err != nil {
		return nil, err
	}
	if timedOut != nil {
		return nil, fmt.Errorf("claude probe on %s did not finish within %s; screen:\n%s", host, qm.ClaudeProbeTimeout, strings.TrimSpace(*timedOut))
	}
	if !d.IsCurrent(ctx, fence) {
		return nil, fmt.Errorf("host `%s` was reconnected/reconfigured during the claude probe; stale result discarded: %w", host, qm.ErrStaleFence)
	}
	loggedIn, email, plan := tools.ReadLoginAnswer("claude", auth)
	set, expires := LoginExpiryDecision(loggedIn, auth)
	out := &ClaudeProbeOutcome{LoggedIn: loggedIn, Email: email, Plan: plan, ExpirySet: set, ExpiresAt: expires}
	if !withUsage {
		return out, nil
	}
	q, ok := qm.ParseClaudeUsageReport(usage, account)
	if !ok {
		q, ok = qm.ParseClaudeUsage(usage, d.Now().In(time.Local), account)
	}
	if !ok {
		if reason := qm.ClaudeUsageErrorReason(usage); usageExit != 0 || reason != "" {
			if reason == "" {
				reason = fmt.Sprintf("claude -p '/usage' exited %d", usageExit)
			}
			out.UsageError = reason
			slog.Warn("claude -p '/usage' failed", "host", host, "account", account, "logged_in", loggedIn, "error", reason)
			return out, nil
		}
		slog.Debug("claude `/usage` reported no plan lines", "host", host, "account", account, "logged_in", loggedIn, "usage", strings.TrimSpace(usage))
		return out, nil
	}
	q.Plan = plan
	if err := d.Store.SetFenced(host, baseKey, q, &qm.Fence{Host: string(fence.HostID), Generation: fence.Generation}); err != nil {
		return nil, err
	}
	out.Quota = &q
	return out, nil
}

func (d ClaudeDeps) fenceOf(ctx context.Context, host string) (ports.HostFence, error) {
	f, err := d.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, err
	}
	if f == nil {
		return ports.HostFence{}, fmt.Errorf("unknown host `%s`", host)
	}
	return *f, nil
}

func (d ClaudeDeps) RefreshClaude(ctx context.Context, host string) (bool, error) {
	if d.KindDisabled != nil && d.KindDisabled(ctx, host) {
		return false, nil
	}
	defer d.Locks.Lock(host)()
	fence, err := d.fenceOf(ctx, host)
	if err != nil {
		return false, err
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		slog.Warn("skipping Claude quota probe because the host HOME is unreadable", "host", host, "error", err)
		return false, err
	}
	ht, _ := d.Tools.Snapshot(host)
	logins := ht.Identities
	input := ClaudePlanInput{
		Host:           host,
		Home:           home,
		Identities:     d.Identities(ctx, host),
		Logins:         logins,
		Live:           d.Live(ctx, host),
		Off:            d.Disabled(ctx, host),
		UnnamedRunning: d.UnnamedRunning(ctx, host),
		StatuslineKeys: d.Store.KeysWithSource("statusline"),
	}
	if err := d.superseded(ctx, fence, "host `%s` was superseded while preparing the Claude quota probe", host); err != nil {
		return false, err
	}
	targets := PlanClaudeTargets(input, d.State.CoolingDown)
	any, sawMissing, touched, succeeded := false, false, false, false
	for _, t := range targets {
		if err := d.superseded(ctx, fence, "host `%s` was superseded during the Claude quota refresh", host); err != nil {
			return false, err
		}
		full := qm.QuotaKey(host, t.Key)
		loginKnown := true
		for _, n := range t.Names {
			if i, ok := logins[n]; !ok || i.LoggedIn == nil {
				loginKnown = false
			}
		}
		if t.LoginOnly && loginKnown {
			continue
		}
		if SkipUsageProbe(loginKnown, d.State.UsageFresh(full)) {
			any = true
			continue
		}
		o, perr := d.RefreshAccount(ctx, host, home, t.Key, t.Account, t.Env, !t.LoginOnly, fence)
		if err := d.superseded(ctx, fence, "host `%s` was superseded before the Claude quota result could be applied", host); err != nil {
			return false, err
		}
		switch {
		case IsSuperseded(perr):
			return false, perr
		case perr != nil:
			retryAfter := d.State.Park(full, t.Evidence.CLISaysLoggedOut)
			slog.Warn("claude quota probe failed; parking this account", "host", host, "key", t.Key, "error", perr, "retry_in_s", int(retryAfter.Seconds()))
		case o == nil:
			sawMissing = true
		default:
			for _, name := range t.Names {
				if d.Record(ctx, host, name, *o, fence) {
					touched = true
				}
			}
			if err := d.superseded(ctx, fence, "host `%s` was superseded while recording Claude identity state", host); err != nil {
				return false, err
			}
			switch {
			case t.LoginOnly:
				if o.LoggedIn != nil {
					d.State.Unpark(full)
					if *o.LoggedIn {
						succeeded = true
					}
				} else {
					d.State.Park(full, false)
				}
			case o.Quota != nil:
				any, succeeded = true, true
				d.State.Unpark(full)
				d.State.MarkUsageSeen(full)
			default:
				loggedOut := o.LoggedIn != nil && !*o.LoggedIn
				retryAfter := d.State.Park(full, loggedOut)
				if o.UsageError != "" {
					slog.Warn("claude -p '/usage' failed; parking this account", "host", host, "key", t.Key, "logged_in", o.LoggedIn, "error", o.UsageError, "retry_in_s", int(retryAfter.Seconds()))
				} else {
					slog.Info("claude reported no plan lines; parking this account", "host", host, "key", t.Key, "logged_in", o.LoggedIn, "retry_in_s", int(retryAfter.Seconds()))
				}
			}
		}
	}
	if err := d.superseded(ctx, fence, "host `%s` was superseded before the Claude quota refresh completed", host); err != nil {
		return false, err
	}
	if touched {
		d.EmitHostChanged(ctx, fence)
	}
	if succeeded {
		d.RefreshOnProbe(ctx, host)
	}
	if sawMissing && !any {
		return false, nil
	}
	return true, nil
}

func debugOptBool(b *bool) string {
	if b == nil {
		return "None"
	}
	return "Some(" + strconv.FormatBool(*b) + ")"
}

func (d ClaudeDeps) ForceProbe(ctx context.Context, host string, account *string) (string, qm.Quota, error) {
	defer d.Locks.Lock(host)()
	fence, err := d.fenceOf(ctx, host)
	if err != nil {
		return "", qm.Quota{}, err
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		slog.Warn("skipping forced Claude quota probe because the host HOME is unreadable", "host", host, "error", err)
		return "", qm.Quota{}, err
	}
	input := ClaudePlanInput{Host: host, Home: home, Identities: d.Identities(ctx, host), UnnamedRunning: true}
	t, ok := ForcedClaudeTarget(PlanClaudeTargets(input, func(string, bool, bool) bool { return false }), account)
	if !ok {
		return "", qm.Quota{}, ErrClaudeUnknownAccount
	}
	full := qm.QuotaKey(host, t.Key)
	if err := d.superseded(ctx, fence, "host `%s` was superseded while preparing the Claude quota probe", host); err != nil {
		return "", qm.Quota{}, err
	}
	o, err := d.RefreshAccount(ctx, host, home, t.Key, t.Account, t.Env, true, fence)
	if err != nil {
		return "", qm.Quota{}, err
	}
	if o == nil {
		return "", qm.Quota{}, ErrClaudeNotInstalled
	}
	touched := false
	for _, name := range t.Names {
		if d.Record(ctx, host, name, *o, fence) {
			touched = true
		}
	}
	if err := d.superseded(ctx, fence, "host `%s` was superseded before the Claude quota result could be applied", host); err != nil {
		return "", qm.Quota{}, err
	}
	if touched {
		d.EmitHostChanged(ctx, fence)
	}
	if o.Quota == nil {
		if o.UsageError != "" {
			return "", qm.Quota{}, fmt.Errorf("claude `-p '/usage'` failed: %s (logged_in = %s)", o.UsageError, debugOptBool(o.LoggedIn))
		}
		return "", qm.Quota{}, fmt.Errorf("claude `/usage` reported no plan lines (logged_in = %s)", debugOptBool(o.LoggedIn))
	}
	d.State.Unpark(full)
	d.State.MarkUsageSeen(full)
	d.RefreshOnProbe(ctx, host)
	if stored, ok := d.Store.Get(full); ok {
		return full, stored, nil
	}
	return full, *o.Quota, nil
}

func (d ClaudeDeps) SweepStale(ctx context.Context, hosts []string) {
	for _, host := range hosts {
		fence, err := d.fenceOf(ctx, host)
		if err != nil {
			continue
		}
		c, err := d.Client(ctx, fence)
		if err != nil {
			continue
		}
		d.Pane.SweepLeftovers(ctx, c, "stale")
	}
}

func (d ClaudeDeps) PollOnce(ctx context.Context, hosts []string) {
	SyncNoFiveHour(d.Rules, d.QuotaCfg(ctx))
	qm.ForEachHost(hosts, func(host string) {
		if d.KindDisabled != nil && d.KindDisabled(ctx, host) {
			return
		}
		ok, err := retrySuperseded(ctx, supersededSleep, func() (bool, error) { return d.RefreshClaude(ctx, host) })
		switch {
		case IsSuperseded(err):
			slog.Info("claude quota refresh superseded by a host reconnect; retrying on the next poll", "host", host, "error", err)
		case err != nil:
			slog.Warn("claude quota refresh failed", "host", host, "error", err)
		case !ok:
			slog.Info("claude not installed; claude quota stays null", "host", host)
		}
		d.RefreshIfDue(ctx, host)
	})
}

func (d ClaudeDeps) Run(ctx context.Context, hosts func(ctx context.Context) []string) {
	d.SweepStale(ctx, hosts(ctx))
	for {
		d.PollOnce(ctx, hosts(ctx))
		if sleepCtx(ctx, qm.ClaudePoll) != nil {
			return
		}
	}
}
