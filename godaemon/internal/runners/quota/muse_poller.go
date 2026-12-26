package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	MusePollerLoopName    = "quota-muse-poller"
	MusePoll              = 5 * time.Minute
	MuseRetryAfterFailure = 15 * time.Minute
	MusePaneTimeout       = 40 * time.Second

	musePaneBegin        = "AM_MUSE_BEGIN"
	musePaneDone         = "AM_MUSE_DONE="
	museProbeLabelPrefix = "am-quota-muse"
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
	Clients             ProbeClients
	Marked              MarkedPane
	Home                func(ctx context.Context, fence ports.HostFence) (string, error)
	Store               interface {
		Get(key string) (qm.Quota, bool)
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
	}
	Backoff *Backoff
}

var errMuseNotLoggedIn = errors.New("muse is not logged in")

var errMuseLoggedInNoUsage = errors.New("muse is logged in but the server sent no usage data")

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

func (d MuseDeps) readUsage(ctx context.Context, host string, fence ports.HostFence, base string, configHome, exe *string) (*qm.Quota, error) {
	text, paneRan := d.paneUsageText(ctx, host, fence, exe, configHome)
	if !paneRan {
		var err error
		text, err = d.CLI(ctx, host, configHome, "usage --json")
		if err != nil {
			return nil, err
		}
	}
	return d.parseUsageText(text, host, base)
}

func (d MuseDeps) parseUsageText(text, host, base string) (*qm.Quota, error) {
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
		return nil, errMuseLoggedInNoUsage
	}
	if json.Unmarshal([]byte(text), &response) != nil || response.Reason != "server_sent_no_usage" || string(response.Allowance) != "null" {
		return nil, fmt.Errorf("unexpected `muse usage --json` output: %s", strings.TrimSpace(text))
	}
	q, ok := d.Store.Get(qm.QuotaKey(host, base))
	if !ok {
		return nil, errMuseLoggedInNoUsage
	}
	q = q.Clone()
	now := d.Backoff.now()
	for _, w := range []*qm.Window{q.FiveHour, q.SevenDay} {
		if w == nil {
			continue
		}
		if w.ResetsAt != nil {
			if reset, valid := qm.ParseUTC(*w.ResetsAt); valid && !reset.After(now) {
				*w = qm.Window{}
				continue
			}
		}
		w.ObservedAt = nil
	}
	q.UpdatedAt = qm.FormatTime(now)
	return &q, nil
}

func (d MuseDeps) paneUsageText(ctx context.Context, host string, fence ports.HostFence, exe, configHome *string) (string, bool) {
	if d.Clients == nil || d.Home == nil || d.Marked.Probe == nil {
		return "", false
	}
	client, err := d.Clients.ClientForFence(ctx, host, fence)
	if err != nil {
		return "", false
	}
	home, err := d.Home(ctx, fence)
	if err != nil {
		return "", false
	}
	label := museProbeLabelPrefix
	if tag, ok := d.Clients.ProbeTag(ctx, host); ok {
		label = hosts.TaggedLabel(label, tag)
	}
	run, err := RunMarkedPane(ctx, d.Marked, client, home, label, map[string]string{}, musePaneCommand(exe, configHome), MusePaneTimeout, musePaneBegin, musePaneDoneOut, func(string) bool { return false })
	if err != nil || run.Kind != MarkedDone {
		return "", false
	}
	return run.Value.text, true
}

func musePaneCommand(exe, configHome *string) string {
	x := "muse"
	if exe != nil && *exe != "" {
		x = *exe
	}
	assign := ""
	if configHome != nil && *configHome != "" {
		assign = "XDG_CONFIG_HOME=" + hosts.SHQuote(*configHome) + " "
	}
	return `printf '\nAM_MUSE_%s\n' BEGIN; ` + assign + hosts.SHQuote(x) + ` usage --json </dev/null 2>&1; rc=$?; printf '\nAM_MUSE_%s=%s\n' DONE "$rc"`
}

type musePaneOut struct {
	rc   int
	text string
}

func musePaneDoneOut(screen string) (musePaneOut, bool) {
	done := strings.LastIndex(screen, musePaneDone)
	if done < 0 {
		return musePaneOut{}, false
	}
	rc := 1
	if fields := strings.Fields(screen[done+len(musePaneDone):]); len(fields) > 0 {
		if v, err := strconv.Atoi(fields[0]); err == nil {
			rc = v
		}
	}
	body := ""
	if i := strings.LastIndex(screen[:done], musePaneBegin); i >= 0 {
		body = screen[i+len(musePaneBegin) : done]
	}
	return musePaneOut{rc: rc, text: strings.TrimSpace(body)}, true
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
	tool, ok := ht.Tools[muse.Kind]
	if !ok || tool.Path == nil {
		return false, nil
	}
	exe := tool.Path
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
		q, err := d.readUsage(ctx, host, fence, base, home, exe)
		if err != nil {
			if errors.Is(err, errMuseLoggedInNoUsage) {
				changed = d.recordIdentityLogin(ctx, host, name, fence, true) || changed
				continue
			}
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
	q, err := d.readUsage(ctx, host, fence, muse.Kind, nil, exe)
	if err != nil {
		switch {
		case errors.Is(err, errMuseNotLoggedIn):
			changed = d.recordLogin(ctx, host, fence, false) || changed
		case errors.Is(err, errMuseLoggedInNoUsage):
			changed = d.recordLogin(ctx, host, fence, true) || changed
			d.emitHostChanged(ctx, fence, changed)
			return true, nil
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
