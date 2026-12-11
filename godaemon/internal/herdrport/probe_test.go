package herdrport

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type probeEnv struct {
	f      *fakeHerdr
	p      *Port
	a      *fakeAuthority
	fence  ports.HostFence
	upAt   int
	pings  atomic.Int64
	starts int
	sleeps []time.Duration
}

func newProbeEnv(t *testing.T, upAt int) *probeEnv {
	t.Helper()
	e := &probeEnv{upAt: upAt, a: &fakeAuthority{}, fence: ports.HostFence{HostID: "local", Generation: 1}}
	e.f = &fakeHerdr{reply: func(method string, params map[string]any) (any, *[2]string) {
		switch method {
		case "ping":
			if n := e.pings.Add(1); e.upAt < 0 || n <= int64(e.upAt) {
				return nil, &[2]string{"unavailable", "no server"}
			}
		case "workspace.close":
			return map[string]any{"ok": true}, nil
		}
		return wireReplies(method, params)
	}}
	c := herdr.NewClient(e.f.serve(t))
	e.p = &Port{Authority: e.a, Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{ports.ProbeSession: c}}}
	e.p.Probe = ProbeServer{
		Start: func() error { e.starts++; return nil },
		Sleep: func(_ context.Context, d time.Duration) error { e.sleeps = append(e.sleeps, d); return nil },
	}
	return e
}

func portKind(t *testing.T, err error) ports.PortErrorKind {
	t.Helper()
	var pe *ports.PortError
	if !errors.As(err, &pe) {
		t.Fatalf("not a port error: %v", err)
	}
	return pe.Kind
}

func TestWorkspaceCloseSendsTheWorkspaceIDRustSends(t *testing.T) {
	e := newProbeEnv(t, 0)
	if err := e.p.WorkspaceClose(context.Background(), e.fence, ports.ProbeSession, "w7"); err != nil {
		t.Fatal(err)
	}
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if !reflect.DeepEqual(e.f.calls, []string{"workspace.close"}) || !reflect.DeepEqual(e.f.params[0], map[string]any{"workspace_id": "w7"}) {
		t.Fatal(e.f.calls, e.f.params)
	}
}

func TestAProbeSessionThatAnswersIsNotStartedAgain(t *testing.T) {
	e := newProbeEnv(t, 0)
	s, err := e.p.EnsureProbeSession(context.Background(), e.fence)
	if err != nil || s != "am-quota" || e.starts != 0 || len(e.sleeps) != 0 || e.pings.Load() != 1 {
		t.Fatal(s, err, e.starts, e.sleeps, e.pings.Load())
	}
}

func TestAProbeSessionThatIsDownIsStartedOnceAndPolledUntilItAnswers(t *testing.T) {
	e := newProbeEnv(t, 3)
	s, err := e.p.EnsureProbeSession(context.Background(), e.fence)
	if err != nil || s != ports.ProbeSession {
		t.Fatal(s, err)
	}
	if e.starts != 1 || e.pings.Load() != 4 || !reflect.DeepEqual(e.sleeps, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond, 500 * time.Millisecond}) {
		t.Fatal("one start, then a ping every 500ms until it answers", e.starts, e.pings.Load(), e.sleeps)
	}
}

func TestAProbeSessionThatNeverAnswersGivesUpAfterFifteenSeconds(t *testing.T) {
	e := newProbeEnv(t, -1)
	s, err := e.p.EnsureProbeSession(context.Background(), e.fence)
	if s != "" || portKind(t, err) != ports.PortUnavailable || !strings.Contains(err.Error(), "the `am-quota` herdr session did not come up") {
		t.Fatal(s, err)
	}
	var waited time.Duration
	for _, d := range e.sleeps {
		waited += d
	}
	if e.starts != 1 || e.pings.Load() != 31 || waited != 15*time.Second {
		t.Fatal(e.starts, e.pings.Load(), waited)
	}
}

func TestAProbeSessionThatCannotBeStartedReportsWhyAndStopsPolling(t *testing.T) {
	e := newProbeEnv(t, -1)
	e.p.Probe.Start = func() error { e.starts++; return errors.New("exec: sh not found") }
	_, err := e.p.EnsureProbeSession(context.Background(), e.fence)
	if portKind(t, err) != ports.PortUnavailable || !strings.Contains(err.Error(), "could not start the `am-quota` herdr session: exec: sh not found") {
		t.Fatal(err)
	}
	if e.starts != 1 || e.pings.Load() != 1 || len(e.sleeps) != 0 {
		t.Fatal(e.starts, e.pings.Load(), e.sleeps)
	}
	e = newProbeEnv(t, -1)
	e.p.Probe.Start = nil
	if _, err := e.p.EnsureProbeSession(context.Background(), e.fence); portKind(t, err) != ports.PortUnavailable || !strings.Contains(err.Error(), "no starter is wired") || e.pings.Load() != 1 {
		t.Fatal(err, e.pings.Load())
	}
}

func TestTheProbeSessionIsOnlyEnsuredOnTheLocalHostUnderACurrentFence(t *testing.T) {
	ctx := context.Background()
	e := newProbeEnv(t, -1)
	if _, err := e.p.EnsureProbeSession(ctx, ports.HostFence{HostID: "m4p", Generation: 1}); portKind(t, err) != ports.PortInvalidInput {
		t.Fatal("a remote host borrows its own session", err)
	}
	e.a.stale = true
	if _, err := e.p.EnsureProbeSession(ctx, e.fence); portKind(t, err) != ports.PortConflict {
		t.Fatal("stale fence", err)
	}
	e.a.stale, e.a.expired = false, true
	if _, err := e.p.EnsureProbeSession(ctx, e.fence); portKind(t, err) != ports.PortConflict || !strings.Contains(err.Error(), "fence expired") {
		t.Fatal("expired fence", err)
	}
	e.a.expired = false
	e.p.Routes = fakeRoutes{host: herdr.NewClient("/nonexistent"), sessions: nil}
	if _, err := e.p.EnsureProbeSession(ctx, e.fence); portKind(t, err) != ports.PortConflict {
		t.Fatal("no route to the probe session", err)
	}
	if e.pings.Load() != 0 || e.starts != 0 || len(e.f.methods()) != 0 {
		t.Fatal("none of these reaches herdr or starts a server", e.pings.Load(), e.starts, e.f.methods())
	}
}

func TestAFenceThatExpiresWhileTheProbeSessionComesUpStopsTheWait(t *testing.T) {
	e := newProbeEnv(t, -1)
	e.p.Probe.Sleep = func(_ context.Context, d time.Duration) error {
		e.sleeps = append(e.sleeps, d)
		e.a.expired = true
		return nil
	}
	_, err := e.p.EnsureProbeSession(context.Background(), e.fence)
	if portKind(t, err) != ports.PortConflict || e.pings.Load() != 1 || len(e.sleeps) != 1 {
		t.Fatal(err, e.pings.Load(), e.sleeps)
	}
	e = newProbeEnv(t, -1)
	ctx, cancel := context.WithCancel(context.Background())
	e.p.Probe.Sleep = nil
	e.p.Probe.Start = func() error { e.starts++; cancel(); return nil }
	if _, err := e.p.EnsureProbeSession(ctx, e.fence); !errors.Is(err, context.Canceled) || e.pings.Load() != 1 {
		t.Fatal("the default wait follows the caller's context", err, e.pings.Load())
	}
}

func TestTheProbeServerIsStartedWithTheCommandRustUses(t *testing.T) {
	cmd := probeServerCommand()
	if !reflect.DeepEqual(cmd.Args, []string{"/bin/sh", "-lc", "exec herdr --session am-quota server"}) || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		t.Fatal(cmd.Args)
	}
}

var _ quota.ProbeSockets = (*Port)(nil)

func TestTheProbeSocketIsTheSessionClientsOwnSocketPath(t *testing.T) {
	e := newProbeEnv(t, 0)
	ctx := context.Background()
	c, _ := e.p.Routes.SessionClient("local", ports.ProbeSession)
	got, err := e.p.ProbeSocket(ctx, e.fence, ports.ProbeSession)
	if err != nil || got == "" || got != c.Socket() {
		t.Fatal("probe workspaces are keyed by the socket the client dials, as Rust keys them", got, err)
	}
	if _, err := e.p.ProbeSocket(ctx, e.fence, "other"); portKind(t, err) != ports.PortConflict {
		t.Fatal("a session without a route has no socket", err)
	}
	e.a.stale = true
	if _, err := e.p.ProbeSocket(ctx, e.fence, ports.ProbeSession); portKind(t, err) != ports.PortConflict {
		t.Fatal("stale fence", err)
	}
	if len(e.f.methods()) != 0 {
		t.Fatal("resolving a socket path sends nothing", e.f.methods())
	}
}
