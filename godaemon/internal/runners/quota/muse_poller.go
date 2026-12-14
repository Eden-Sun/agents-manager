package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	MusePollerLoopName    = "quota-muse-poller"
	MusePoll              = 5 * time.Minute
	MuseRetryAfterFailure = 15 * time.Minute
)

type MuseDeps struct {
	Disabled  func(ctx context.Context, host, kind string) bool
	Fence     func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent func(ctx context.Context, fence ports.HostFence) bool
	Tools     interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect              func(ctx context.Context, host string) error
	CLI                 func(ctx context.Context, host string, configHome *string, args string) (string, error)
	IdentityHome        func(ctx context.Context, host string, identity *string, kind, varName string) (*string, error)
	Identities          func(ctx context.Context, host string) []tools.Identity
	Base                func(host, kind string, identity *string) string
	SetLoggedIn         func(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool
	RecordIdentityLogin func(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool
	EmitHostChanged     func(ctx context.Context, fence ports.HostFence)
	Store               interface {
		Get(key string) (qm.Quota, bool)
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
	}
	Backoff *Backoff
}

var errMuseNotLoggedIn = errors.New("muse is not logged in")

func (d MuseDeps) recordLogin(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool {
	if d.SetLoggedIn == nil {
		return false
	}
	return d.SetLoggedIn(ctx, host, fence, loggedIn)
}

func (d MuseDeps) recordIdentityLogin(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool {
	if d.RecordIdentityLogin == nil {
		return false
	}
	return d.RecordIdentityLogin(ctx, host, name, fence, loggedIn)
}

func (d MuseDeps) emitHostChanged(ctx context.Context, fence ports.HostFence, changed bool) {
	if changed && d.EmitHostChanged != nil {
		d.EmitHostChanged(ctx, fence)
	}
}

func (d MuseDeps) readUsage(ctx context.Context, host, base string, configHome *string) (*qm.Quota, error) {
	text, err := d.CLI(ctx, host, configHome, "usage --json")
	if err != nil {
		return nil, err
	}
	if q := muse.QuotaFromUsage(text); q != nil {
		return q, nil
	}
	if muse.NotLoggedIn(text) {
		return nil, errMuseNotLoggedIn
	}
	var response struct {
		Reason    string          `json:"reason"`
		Allowance json.RawMessage `json:"allowance"`
	}
	if json.Unmarshal([]byte(text), &response) == nil && response.Reason == "api_key" {
		return nil, nil
	}
	if json.Unmarshal([]byte(text), &response) != nil || response.Reason != "server_sent_no_usage" || string(response.Allowance) != "null" {
		return nil, fmt.Errorf("unexpected `muse usage --json` output: %s", strings.TrimSpace(text))
	}
	q, ok := d.Store.Get(qm.QuotaKey(host, base))
	if !ok {
		return nil, nil
	}
	now := d.Backoff.now()
	for _, w := range []*qm.Window{q.FiveHour, q.SevenDay} {
		if w != nil && w.ResetsAt != nil {
			if reset, valid := qm.ParseUTC(*w.ResetsAt); valid && !reset.After(now) {
				*w = qm.Window{}
			}
		}
	}
	q.UpdatedAt = qm.FormatTime(now)
	return &q, nil
}

func (d MuseDeps) RefreshMuse(ctx context.Context, host string) (bool, error) {
	ok, err := d.refreshMuse(ctx, host)
	if err == nil && d.Backoff != nil {
		d.Backoff.Clear(host)
	}
	return ok, err
}

func (d MuseDeps) RefreshAfterLogin(ctx context.Context, host string) (bool, error) {
	if d.Backoff != nil {
		d.Backoff.Clear(host)
	}
	return d.RefreshMuse(ctx, host)
}

func (d MuseDeps) refreshMuse(ctx context.Context, host string) (bool, error) {
	if d.Disabled(ctx, host, muse.Kind) {
		return false, nil
	}
	f, err := d.Fence(ctx, host)
	if err != nil {
		return false, err
	}
	if f == nil {
		return false, fmt.Errorf("unknown host `%s`", host)
	}
	fence := *f
	if _, ok := d.Tools.Snapshot(host); !ok {
		if err := d.Detect(ctx, host); err != nil {
			return false, err
		}
	}
	if !d.IsCurrent(ctx, fence) {
		return false, fmt.Errorf("host `%s` changed before its muse quota probe: %w", host, qm.ErrStaleFence)
	}
	ht, _ := d.Tools.Snapshot(host)
	if t, ok := ht.Tools[muse.Kind]; !ok || t.Path == nil {
		return false, nil
	}
	changed := false
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != muse.Kind {
			continue
		}
		name := idn.Name
		home, err := d.IdentityHome(ctx, host, &name, muse.Kind, muse.ConfigHomeVar)
		if err != nil {
			slog.Warn("muse identity quota: XDG_CONFIG_HOME not resolved", "host", host, "identity", name, "error", err)
			continue
		}
		if home == nil {
			continue
		}
		base := d.Base(host, muse.Kind, &name)
		q, err := d.readUsage(ctx, host, base, home)
		if err != nil {
			if errors.Is(err, errMuseNotLoggedIn) {
				changed = d.recordIdentityLogin(ctx, host, name, fence, false) || changed
			}
			slog.Warn("muse identity quota refresh failed", "host", host, "identity", name, "error", err)
			continue
		}
		if q != nil {
			changed = d.recordIdentityLogin(ctx, host, name, fence, true) || changed
			if err := d.Store.SetFenced(host, base, *q, qmFence(fence)); err != nil {
				d.emitHostChanged(ctx, fence, changed)
				return false, err
			}
		}
	}
	q, err := d.readUsage(ctx, host, muse.Kind, nil)
	if err != nil {
		if errors.Is(err, errMuseNotLoggedIn) {
			changed = d.recordLogin(ctx, host, fence, false) || changed
		}
		d.emitHostChanged(ctx, fence, changed)
		return false, err
	}
	if q != nil {
		changed = d.recordLogin(ctx, host, fence, true) || changed
		if err := d.Store.SetFenced(host, muse.Kind, *q, qmFence(fence)); err != nil {
			d.emitHostChanged(ctx, fence, changed)
			return false, err
		}
	}
	d.emitHostChanged(ctx, fence, changed)
	return true, nil
}

func (d MuseDeps) RefreshMuseIfDue(ctx context.Context, host string) (*bool, error) {
	if d.Backoff.CoolingDown(host) {
		return nil, nil
	}
	ok, err := retrySuperseded(ctx, supersededSleep, func() (bool, error) { return d.RefreshMuse(ctx, host) })
	if err != nil {
		if !IsSuperseded(err) {
			d.Backoff.ParkFailure(host, MuseRetryAfterFailure)
		}
		return nil, err
	}
	return &ok, nil
}

func (d MuseDeps) PollOnce(ctx context.Context, hosts []string) {
	qm.ForEachHost(hosts, func(host string) {
		got, err := d.RefreshMuseIfDue(ctx, host)
		switch {
		case IsSuperseded(err):
			slog.Info("muse quota refresh superseded by a host reconnect; retrying on the next poll", "host", host, "error", err)
		case err != nil:
			slog.Warn("muse quota refresh failed; parking this host", "host", host, "error", err)
		case got == nil:
			slog.Debug("muse quota probe skipped (parked after a failure)", "host", host)
		case !*got:
			slog.Debug("muse not installed or disabled; muse quota stays null", "host", host)
		}
	})
}

func (d MuseDeps) Run(ctx context.Context, hosts func(ctx context.Context) []string) {
	every(ctx, 0, MusePoll, func() { d.PollOnce(ctx, hosts(ctx)) })
}
