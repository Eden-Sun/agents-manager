package preview

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recShellExec struct {
	res   ports.ExecResult
	err   error
	calls []string
}

func (r *recShellExec) Exec(_ context.Context, f ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	r.calls = append(r.calls, string(f.HostID)+"|"+cmd)
	return r.res, r.err
}

type shellHosts struct {
	fences map[ports.HostID]*ports.HostFence
	up     map[string]bool
	path   map[string]string
}

func (h shellHosts) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return h.fences[host], nil
}
func (h shellHosts) Connected(host string) bool    { return h.up[host] }
func (h shellHosts) RemotePath(host string) string { return h.path[host] }

func twoHosts() shellHosts {
	return shellHosts{
		fences: map[ports.HostID]*ports.HostFence{"local": {HostID: "local", Generation: 1}, "m4p": {HostID: "m4p", Generation: 5}},
		up:     map[string]bool{"m4p": true},
		path:   map[string]string{"m4p": "/opt/homebrew/bin"},
	}
}

func TestHostShellRunsOnTheRemoteHostWithItsPathPrefix(t *testing.T) {
	x := &recShellExec{res: ports.ExecResult{Stdout: "out"}}
	sh := HostShell{Exec: x, Hosts: twoHosts(), Host: "m4p"}
	out, ok := sh.Run(lctx, "lsof -nP")
	if !ok || out != "out" || len(x.calls) != 1 {
		t.Fatalf("%q %v %v", out, ok, x.calls)
	}
	if !strings.HasPrefix(x.calls[0], "m4p|") || !strings.Contains(x.calls[0], "/opt/homebrew/bin") || !strings.HasSuffix(x.calls[0], "lsof -nP") {
		t.Fatalf("%q", x.calls[0])
	}
}

func TestHostShellRefusesLocalDisconnectedAndFailedRuns(t *testing.T) {
	x := &recShellExec{res: ports.ExecResult{Stdout: "out"}}
	h := twoHosts()
	if _, ok := (HostShell{Exec: x, Hosts: h, Host: "local"}).Run(lctx, "x"); ok {
		t.Fatal("the remote shell never runs on local")
	}
	h.up["m4p"] = false
	if _, ok := (HostShell{Exec: x, Hosts: h, Host: "m4p"}).Run(lctx, "x"); ok {
		t.Fatal("a disconnected host is not asked")
	}
	if _, ok := (HostShell{Exec: x, Hosts: h, Host: "nope"}).Run(lctx, "x"); ok || len(x.calls) != 0 {
		t.Fatalf("%v", x.calls)
	}
	h.up["m4p"] = true
	for _, bad := range []*recShellExec{{err: errors.New("ssh down")}, {res: ports.ExecResult{Stdout: "half", ExitCode: 1}}, {res: ports.ExecResult{Stdout: "half", StdoutTruncated: true}}} {
		if out, ok := (HostShell{Exec: bad, Hosts: h, Host: "m4p"}).Run(lctx, "x"); ok || out != "" {
			t.Fatalf("%q %v", out, ok)
		}
	}
}

type fakeSessions struct {
	shellHosts
	byRun, byBot map[string]string
	down         map[ports.SessionID]bool
	err          error
}

func (s fakeSessions) SessionForBot(_ context.Context, bot ports.BotID, _ ports.HostID) (*ports.SessionID, error) {
	if v, ok := s.byBot[string(bot)]; ok {
		id := ports.SessionID(v)
		return &id, s.err
	}
	return nil, s.err
}

func (s fakeSessions) SessionForRun(_ context.Context, run ports.RunID) (*ports.SessionID, error) {
	if v, ok := s.byRun[string(run)]; ok {
		id := ports.SessionID(v)
		return &id, s.err
	}
	return nil, s.err
}

func (s fakeSessions) IsConnected(_ context.Context, _ ports.HostFence, session ports.SessionID) (bool, error) {
	return !s.down[session], nil
}

func liveEnvs(h *fakeHerdr, s fakeSessions) LiveEnvs {
	return LiveEnvs{Herdr: h, Sessions: s, Exec: &recShellExec{}, Hosts: s.shellHosts, Management: "agents-manager"}
}

func TestLiveEnvsPickTheSessionOfTheRunTheBotOrTheManager(t *testing.T) {
	h := newFakeHerdr()
	s := fakeSessions{shellHosts: twoHosts(), byRun: map[string]string{"r1": "run-sess"}, byBot: map[string]string{"b1": "bot-sess"}, down: map[ports.SessionID]bool{}}
	l := liveEnvs(h, s)
	e, err := l.ForRun(lctx, db.Run{ID: "r1", BotID: "b1"})
	if err != nil {
		t.Fatal(err)
	}
	e.PaneAlive(lctx, "p")
	if e, ok := l.ForBot(lctx, "b1"); !ok {
		t.Fatal("bot env")
	} else {
		e.PaneAlive(lctx, "p")
	}
	l.Fallback().PaneAlive(lctx, "p")
	want := "local@1/run-sess get p\nlocal@1/bot-sess get p\nlocal@1/agents-manager get p"
	if h.joined() != want {
		t.Fatalf("calls:\n%s", h.joined())
	}
}

func TestLiveEnvsRefuseWhenTheSessionIsUnknownOrDown(t *testing.T) {
	h := newFakeHerdr()
	s := fakeSessions{shellHosts: twoHosts(), byRun: map[string]string{"r1": "run-sess"}, byBot: map[string]string{"b1": "bot-sess"}, down: map[ports.SessionID]bool{"run-sess": true, "bot-sess": true}}
	l := liveEnvs(h, s)
	_, err := l.ForRun(lctx, db.Run{ID: "r1"})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || lc.Message != "no Herdr session is available for run `r1`" {
		t.Fatalf("%v", err)
	}
	if _, ok := l.ForBot(lctx, "b1"); ok {
		t.Fatal("a session herdr is not connected to must not be touched")
	}
	if _, err := l.ForRun(lctx, db.Run{ID: "unknown"}); err == nil {
		t.Fatal("unknown run")
	}
	if _, ok := l.ForBot(lctx, "unknown"); ok {
		t.Fatal("unknown bot")
	}
	if _, err := (LiveEnvs{}).ForRun(lctx, db.Run{ID: "r1"}); err == nil {
		t.Fatal("unwired")
	}
	if h.joined() != "" {
		t.Fatalf("nothing may reach herdr:\n%s", h.joined())
	}
}

func TestLiveEnvsRemoteIsTheSSHShellOfThatHost(t *testing.T) {
	x := &recShellExec{res: ports.ExecResult{Stdout: "123\n"}}
	l := LiveEnvs{Exec: x, Hosts: twoHosts()}
	e := l.Remote("m4p")
	if s := e.PortState(lctx, 5173); s == nil || !*s {
		t.Fatal("port state over ssh")
	}
	if len(x.calls) != 1 || !strings.HasPrefix(x.calls[0], "m4p|") || !strings.Contains(x.calls[0], "5173") {
		t.Fatalf("%v", x.calls)
	}
	if _, err := e.Spawn(lctx, "p", "/x", "y"); !errors.Is(err, ErrRemoteSpawnUnsupported) {
		t.Fatalf("%v", err)
	}
}

type lanFlag bool

func (l lanFlag) Enabled() bool { return bool(l) }

func TestLiveSettingsFollowExternalAccessAndTheConfig(t *testing.T) {
	if (LiveSettings{}).AllowLAN() {
		t.Fatal("unwired external access is closed")
	}
	if (LiveSettings{}).Preview(lctx).Port() != DefaultProxyPort {
		t.Fatal("default port")
	}
	port := uint16(9100)
	s := LiveSettings{Access: lanFlag(true), Cfg: func(context.Context) PreviewCfg { return PreviewCfg{ProxyPort: &port} }}
	if !s.AllowLAN() || s.Preview(lctx).Port() != 9100 {
		t.Fatal("settings")
	}
}

func TestLiveEventsPublishOnTheBusEvenAfterTheRequestIsGone(t *testing.T) {
	bus := eventbus.NewBus()
	rx := bus.Subscribe()
	defer rx.Close()
	ctx, cancel := context.WithCancel(lctx)
	cancel()
	LiveEvents{Sink: &eventbus.Sink{Bus: bus}}.Emit(ctx, "preview_changed", map[string]any{"bot_id": "b1", "port": 5173})
	wait, stop := context.WithTimeout(lctx, 2*time.Second)
	defer stop()
	ev, err := rx.Recv(wait)
	if err != nil || ev.Kind != "preview_changed" || !strings.Contains(string(ev.Data()), `"bot_id":"b1"`) {
		t.Fatalf("%+v %v", ev, err)
	}
	LiveEvents{}.Emit(lctx, "preview_changed", nil)
}
