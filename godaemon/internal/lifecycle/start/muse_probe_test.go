package start

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type museProbeClock struct{ ports.Clock }

func (museProbeClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type museProbeRoutes struct {
	Routes
	client *museProbeFake
}

func (r museProbeRoutes) Herdr(context.Context, string, ports.SessionID, *ports.HostFence) (HerdrClient, bool) {
	return r.client, true
}

type museProbeLauncher struct{ Launcher }

func (l museProbeLauncher) Prepare(ctx context.Context, r LaunchRequest) (LaunchPlan, error) {
	p, err := l.Launcher.Prepare(ctx, r)
	bin := "/fake/bots/" + r.Bot.ID + "/bin"
	p.ShimDir = &bin
	return p, err
}

type museProbeFake struct {
	*fakeHerdr
	busyEvery     int
	shellChange   bool
	probeOK       bool
	probeErr      error
	inspect, sent int
	deadline      time.Time
	cancel        context.CancelFunc
}

func (f *museProbeFake) MusePaneState(ctx context.Context, pane string) (*ports.HerdrPaneInfo, ports.HerdrPaneShell, error) {
	if err := ctx.Err(); err != nil {
		return nil, ports.HerdrPaneShell{}, err
	}
	f.inspect++
	pid := int64(42)
	if f.shellChange && f.inspect > 1 {
		pid++
	}
	p := &ports.HerdrPaneInfo{ID: pane}
	s := ports.HerdrPaneShell{ShellPID: &pid}
	if f.inspect > f.busyEvery {
		s.ForegroundProcesses = []ports.HerdrProcessInfo{{PID: &pid, Argv: []string{"/usr/bin/bash"}}}
	}
	return p, s, nil
}

func (f *museProbeFake) MuseProbe(ctx context.Context, pane, line, marker string) (string, error) {
	f.sent++
	deadline, ok := ctx.Deadline()
	if !ok || (f.sent > 1 && !deadline.Equal(f.deadline)) {
		return "", errors.New("probe did not share one deadline")
	}
	f.deadline = deadline
	if !strings.Contains(line, "command -v muse") || strings.Contains(line, marker) || !strings.HasSuffix(line, "\n") {
		return "", errors.New("invalid probe command")
	}
	if f.probeErr != nil {
		return "", f.probeErr
	}
	if !f.probeOK {
		return marker + "-\n", nil
	}
	if f.cancel != nil {
		f.cancel()
	}
	return marker + "+\n", nil
}

func (f *museProbeFake) MuseStart(ctx context.Context, name, pane string, args []string, timeout uint64) (herdr.AgentInfo, error) {
	return f.AgentStart(name, muse.Kind, pane, args, timeout)
}

func TestMuseStartRefusesWhenShimCannotBeInstalled(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("fixture", muse.Kind)
	deps := newFakeLaunch()
	deps.noShim = true
	e.svc.d.Launcher = ServiceLauncher{S: e.svc, Deps: deps}
	_, err := e.svc.StartBot(t.Context(), bot.ID)
	if err == nil || !strings.Contains(err.Error(), "shim installation failed") || len(e.sw.herdr.callsTo("agent.start")) != 0 {
		t.Fatalf("error=%v calls=%v", err, e.sw.herdr.methods())
	}
}

func TestMuseStartOnlyProbesAReadyOriginalShell(t *testing.T) {
	for _, tc := range []struct {
		name   string
		busy   int
		ok     bool
		fail   error
		start  error
		change bool
		cancel bool
		sends  int
		calls  int
		wantOK bool
	}{
		{name: "shell becomes ready", busy: 2, ok: true, sends: 1, calls: 1, wantOK: true},
		{name: "wrong executable", sends: 1},
		{name: "canceled after probe", ok: true, cancel: true, sends: 1},
		{name: "partial send", fail: errors.New("partial send"), sends: 1},
		{name: "ambiguous launch", ok: true, start: errors.New("connection failed"), sends: 1, calls: 1},
		{name: "same shell retries", ok: true, start: &herdr.HerdrError{Code: "agent_pane_busy", Message: "not an available shell"}, sends: 2, calls: 2, wantOK: true},
		{name: "changed shell never receives another probe", ok: true, start: &herdr.HerdrError{Code: "agent_pane_busy", Message: "not an available shell"}, change: true, sends: 1, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, "")
			bot := e.bot("fixture", muse.Kind)
			probe := &museProbeFake{fakeHerdr: e.sw.herdr, busyEvery: tc.busy, probeOK: tc.ok, probeErr: tc.fail, shellChange: tc.change}
			e.svc.d.Clock = museProbeClock{e.svc.d.Clock}
			e.svc.d.Routes = museProbeRoutes{Routes: e.svc.d.Routes, client: probe}
			e.svc.d.Launcher = museProbeLauncher{e.svc.d.Launcher}
			e.sw.herdr.failNext["agent.start"] = tc.start
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				probe.cancel = cancel
			}
			_, err := e.svc.StartBot(ctx, bot.ID)
			if probe.sent != tc.sends || len(e.sw.herdr.callsTo("agent.start")) != tc.calls || (err == nil) != tc.wantOK {
				t.Fatalf("probes=%d methods=%v error=%v", probe.sent, e.sw.herdr.methods(), err)
			}
			if tc.busy > 0 && probe.inspect != tc.busy+1 {
				t.Fatalf("shell readiness was checked %d times", probe.inspect)
			}
			if !tc.wantOK && !slices.Contains(e.sw.herdr.methods(), "pane.close") {
				t.Fatalf("failed launch left a pane: %v", e.sw.herdr.methods())
			}
		})
	}
}
