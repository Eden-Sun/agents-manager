package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	GrokRetryAfterFailure = 5 * time.Minute
	GrokProbeBrowser      = "/usr/bin/true"
	GrokProbeLabel        = "am-quota-grok"
	ShellReadyAttempts    = 12
)

var ErrGrokNotLoggedIn = errors.New("grok is not logged in on this host")

type ProbeClient struct {
	Herdr  ProbeHerdr
	Socket string
}

type GrokDeps struct {
	Disabled  func(ctx context.Context, host string) bool
	Fence     func(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent func(ctx context.Context, fence ports.HostFence) bool
	Home      func(ctx context.Context, fence ports.HostFence) (string, error)
	Tools     interface {
		Snapshot(host string) (tools.HostTools, bool)
	}
	Detect        func(ctx context.Context, host string) error
	MarkLoggedOut func(host string)
	Client        func(ctx context.Context, fence ports.HostFence) (ProbeClient, error)
	Label         func(ctx context.Context, host string) string
	Probes        *probews.Registry
	Store         interface {
		SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
	}
	Locks         ProbeLocks
	Backoff       *Backoff
	Sleep         func(ctx context.Context, d time.Duration) error
	Now           func() time.Time
	NewName       func() string
	ShellReadyGap time.Duration
}

func (d GrokDeps) sleep(ctx context.Context, dur time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	return sleepCtx(ctx, dur)
}

func (d GrokDeps) loggedIn(host string) *bool {
	ht, ok := d.Tools.Snapshot(host)
	if !ok {
		return nil
	}
	t, ok := ht.Tools["grok"]
	if !ok {
		return nil
	}
	return t.LoggedIn
}

func (d GrokDeps) ensureDetected(ctx context.Context, host string) error {
	if _, ok := d.Tools.Snapshot(host); ok {
		return nil
	}
	return d.Detect(ctx, host)
}

func GrokPaneReady(info *herdr.PaneInfo) bool {
	if info == nil || info.Agent == nil || *info.Agent != "grok" || info.AgentStatus == nil {
		return false
	}
	switch *info.AgentStatus {
	case herdr.StatusIdle, herdr.StatusWorking, herdr.StatusBlocked:
		return true
	case herdr.StatusDone, herdr.StatusUnknown:
		return false
	}
	return false
}

func (d GrokDeps) StartWhenShellReady(ctx context.Context, c ProbeHerdr, name, paneID string) (herdr.AgentInfo, error) {
	gap := d.ShellReadyGap
	if gap == 0 {
		gap = 500 * time.Millisecond
	}
	for attempt := 1; ; attempt++ {
		info, err := c.AgentStart(name, "grok", paneID, nil, 60_000)
		if err != nil && PaneBusy(err) && attempt < ShellReadyAttempts {
			slog.Debug("grok probe: the pane's shell is not ready yet; retrying agent.start", "pane", paneID, "attempt", attempt)
			if serr := d.sleep(ctx, gap); serr != nil {
				return info, serr
			}
			continue
		}
		return info, err
	}
}

func (d GrokDeps) waitForGrokPane(ctx context.Context, c ProbeHerdr, paneID string, limit time.Duration) error {
	deadline := d.Now().Add(limit)
	for {
		info, err := c.PaneGet(paneID)
		if err != nil {
			return err
		}
		if GrokPaneReady(info) {
			return nil
		}
		if !d.Now().Before(deadline) {
			return fmt.Errorf("grok did not come up in the probe pane %s within %s", paneID, limit)
		}
		if err := d.sleep(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

func (d GrokDeps) RefreshGrok(ctx context.Context, host string) (bool, error) {
	ok, err := d.refreshGrok(ctx, host)
	if err == nil && d.Backoff != nil {
		d.Backoff.Clear(qm.QuotaKey(host, "grok"))
	}
	return ok, err
}

func (d GrokDeps) refreshGrok(ctx context.Context, host string) (bool, error) {
	if d.Disabled(ctx, host) {
		return false, nil
	}
	defer d.Locks.Lock(host)()
	fence, err := d.Fence(ctx, host)
	if err != nil {
		return false, err
	}
	if fence == nil {
		return false, fmt.Errorf("unknown host `%s`", host)
	}
	cwd, err := d.Home(ctx, *fence)
	if err != nil {
		return false, err
	}
	if !d.IsCurrent(ctx, *fence) {
		return false, fmt.Errorf("host `%s` changed while resolving HOME", host)
	}
	if err := d.ensureDetected(ctx, host); err != nil {
		return false, err
	}
	if !d.IsCurrent(ctx, *fence) {
		return false, fmt.Errorf("host `%s` changed before its Grok quota probe", host)
	}
	ht, _ := d.Tools.Snapshot(host)
	if t, ok := ht.Tools["grok"]; !ok || t.Path == nil {
		return false, nil
	}
	if li := d.loggedIn(host); li == nil || !*li {
		return false, nil
	}
	pc, err := d.Client(ctx, *fence)
	if err != nil {
		return false, err
	}
	c := pc.Herdr
	ws, pane, err := c.WorkspaceCreate(cwd, d.Label(ctx, host), map[string]string{"BROWSER": GrokProbeBrowser})
	if err != nil {
		return false, err
	}
	release := d.Probes.Register(ctx, pc.Socket, ws.WorkspaceID)
	closeProbe := func() {
		defer release()
		if err := c.WorkspaceClose(ws.WorkspaceID); err != nil {
			slog.Warn("grok quota probe workspace not closed", "workspace", ws.WorkspaceID, "error", err)
			return
		}
		d.Probes.Closed(context.WithoutCancel(ctx), pc.Socket, ws.WorkspaceID)
	}
	defer closeProbe()

	name := d.NewName()
	if _, err := d.StartWhenShellReady(ctx, c, name, pane.PaneID); err != nil {
		if !NameLost(err) {
			return false, err
		}
		slog.Debug("grok probe: herdr dropped the agent name at start; waiting on the pane instead", "host", host, "pane", pane.PaneID)
	}
	if err := d.waitForGrokPane(ctx, c, pane.PaneID, 60*time.Second); err != nil {
		return false, err
	}
	if err := d.sleep(ctx, 3*time.Second); err != nil {
		return false, err
	}
	if err := c.PaneSendText(pane.PaneID, "/usage"); err != nil {
		return false, err
	}
	if err := d.sleep(ctx, 800*time.Millisecond); err != nil {
		return false, err
	}
	if err := c.PaneSendKeys(pane.PaneID, []string{"Enter"}); err != nil {
		return false, err
	}
	deadline := d.Now().Add(qm.GrokDialogTimeout)
	last := ""
	for d.Now().Before(deadline) {
		if err := d.sleep(ctx, 900*time.Millisecond); err != nil {
			return false, err
		}
		last = ""
		if r, err := c.PaneRead(pane.PaneID, "visible", 120); err == nil {
			last = r.Text
		}
		if IsGrokLoginScreen(last) {
			return false, ErrGrokNotLoggedIn
		}
		if q, ok := qm.ParseGrokProbeScreen(host, ht.UTCOffsetSecs, last, d.Now()); ok {
			if err := d.Store.SetFenced(host, "grok", q, &qm.Fence{Host: string(fence.HostID), Generation: fence.Generation}); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	slog.Debug("grok /usage did not render a limit row", "host", host, "screen", last)
	return false, fmt.Errorf("grok `/usage` on %s did not report a limit within %s", host, qm.GrokDialogTimeout)
}

func (d GrokDeps) RefreshGrokIfDue(ctx context.Context, host string) (*bool, error) {
	if d.Disabled(ctx, host) {
		return nil, nil
	}
	key := qm.QuotaKey(host, "grok")
	if err := d.ensureDetected(ctx, host); err != nil {
		return nil, err
	}
	if !ShouldProbeGrok(d.loggedIn(host), d.Backoff.CoolingDown(key)) {
		return nil, nil
	}
	ok, err := retrySuperseded(ctx, d.sleep, func() (bool, error) { return d.RefreshGrok(ctx, host) })
	switch {
	case err == nil:
		return &ok, nil
	case errors.Is(err, ErrGrokNotLoggedIn):
		d.MarkLoggedOut(host)
		return nil, nil
	case IsSuperseded(err):
		return nil, err
	default:
		d.Backoff.ParkFailure(key, GrokRetryAfterFailure)
		return nil, err
	}
}

func GrokProbeName(ulid string) string {
	tail := ulid
	if len(tail) > 20 {
		tail = tail[20:]
	}
	return "amquota" + strings.ToLower(tail)
}

func (d GrokDeps) PollOnce(ctx context.Context, hosts []string) {
	qm.ForEachHost(hosts, func(host string) {
		got, err := d.RefreshGrokIfDue(ctx, host)
		switch {
		case IsSuperseded(err):
			slog.Info("grok quota refresh superseded by a host reconnect; retrying on the next poll", "host", host, "error", err)
		case err != nil:
			slog.Warn("grok quota refresh failed; parking this host", "host", host, "error", err)
		case got == nil:
			slog.Debug("grok probe skipped (logged out or cooling down)", "host", host)
		case !*got:
			slog.Info("grok not installed; grok quota stays null", "host", host)
		}
	})
}

func (d GrokDeps) Run(ctx context.Context, sweep func(ctx context.Context), hosts func(ctx context.Context) []string) {
	sweep(ctx)
	for {
		d.PollOnce(ctx, hosts(ctx))
		if sleepCtx(ctx, qm.GrokPoll) != nil {
			return
		}
	}
}
