//go:build unix

package mgr

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type countingSSH struct {
	ports.SSHPort
	mode ports.Mode
	mu   sync.Mutex
	log  []string
}

func (c *countingSSH) PortMode() ports.Mode { return c.mode }

func (c *countingSSH) note(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, s)
}

func (c *countingSSH) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.log)
}

func (c *countingSSH) StartMaster(ctx context.Context, host string, args []string) (ports.SSHMaster, error) {
	c.note("master " + host)
	if c.SSHPort == nil {
		return nil, errors.New("denied")
	}
	return c.SSHPort.StartMaster(ctx, host, args)
}

func (c *countingSSH) Control(ctx context.Context, args []string) ([]byte, error) {
	c.note("control " + strings.Join(args, " "))
	if c.SSHPort == nil {
		return nil, errors.New("denied")
	}
	return c.SSHPort.Control(ctx, args)
}

type denyExec struct {
	mu    sync.Mutex
	calls int
}

func (*denyExec) PortMode() ports.Mode { return ports.ModeReplay }
func (d *denyExec) refuse() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	return errors.New("denied")
}
func (d *denyExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	return ports.ExecResult{}, d.refuse()
}
func (d *denyExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return d.refuse()
}
func (d *denyExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, d.refuse()
}

func TestNewTakesTheDaemonsOnlyHostauthAndRefusesASecondOwner(t *testing.T) {
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	exec := &denyExec{}
	ssh := &countingSSH{mode: ports.ModeReplay}
	for _, c := range []Config{{Exec: exec, SSH: ssh}, {Auth: auth, SSH: ssh}, {Auth: auth, Exec: exec}} {
		if m, err := New(c); err == nil || m != nil {
			t.Fatalf("a missing dependency must be refused: %+v", c)
		}
	}
	if _, err := New(Config{Auth: auth, Exec: exec, SSH: ssh}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Auth: auth, Exec: exec, SSH: ssh}); !errors.Is(err, hostauth.ErrHooksTaken) {
		t.Fatalf("a second manager on the same hostauth must be refused: %v", err)
	}
}

func TestReplayModeNeverTouchesSSHOrRemoteExec(t *testing.T) {
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	exec := &denyExec{}
	ssh := &countingSSH{mode: ports.ModeReplay}
	rec := &recorder{}
	m, err := New(Config{Auth: auth, Exec: exec, SSH: ssh, Hooks: rec, Slug: "replay-" + strconv.Itoa(os.Getpid()), HasSlug: true})
	if err != nil {
		t.Fatal(err)
	}
	owned := []string{m.ctlPath("gpu"), m.localSockPath("gpu")}
	if err := os.MkdirAll(filepath.Dir(owned[0]), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(owned[0])) })
	for _, p := range owned {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	untouched := func(step string) {
		t.Helper()
		for _, p := range owned {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("%s removed a path replay never created: %s", step, p)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(joined)
	}()
	m.Apply([]hosts.HostCfg{gpuCfg()})
	if m.Client("gpu") != nil {
		t.Fatal("replay constructed a real herdr client")
	}
	time.Sleep(100 * time.Millisecond)
	if st, ok := m.StatusOf("gpu"); !ok || st.Connected || st.Error != ReplayError {
		t.Fatalf("status %+v %v", st, ok)
	}
	start := time.Now()
	if connected, msg, ok := m.Reconnect(context.Background(), "gpu"); !ok || connected || msg != ReplayError {
		t.Fatalf("reconnect %v %q %v", connected, msg, ok)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("replay reconnect answers at once, without the connection wait")
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if connected, msg, ok := m.Reconnect(canceled, "gpu"); !ok || connected || msg != ReplayError {
		t.Fatalf("a canceled replay reconnect still answers the fixed error: %v %q %v", connected, msg, ok)
	}
	if _, _, ok := m.Reconnect(context.Background(), "nope"); ok {
		t.Fatal("an unknown host is not found")
	}
	untouched("Reconnect")
	if err := m.ControlForward(context.Background(), "gpu", "cancel", 1, 2); err == nil {
		t.Fatal("replay must refuse port forwarding")
	}
	m.Remove("gpu")
	untouched("Remove")
	m.Apply([]hosts.HostCfg{gpuCfg()})
	cancel()
	<-joined
	untouched("Shutdown")
	if len(ssh.calls()) != 0 || exec.calls != 0 || rec.count(func(r *recorder) int { return r.connected }) != 0 {
		t.Fatalf("replay touched ssh %v or exec %d", ssh.calls(), exec.calls)
	}
}

func TestHostsWaitForTheLoopAndTheLoopJoinsEveryWorker(t *testing.T) {
	m, rec, ssh, start := newLoopManager(t)
	m.Apply([]hosts.HostCfg{gpuCfg()})
	time.Sleep(200 * time.Millisecond)
	if len(ssh.calls()) != 0 {
		t.Fatalf("nothing may dial before the loop runs: %v", ssh.calls())
	}
	stop := start()
	waitFor(t, "connected", func() bool {
		st, _ := m.StatusOf("gpu")
		return st.Connected
	})
	waitFor(t, "post-connect hook", func() bool { return rec.count(func(r *recorder) int { return r.connected }) == 1 })
	if got := ssh.calls(); !slices.Equal(got, []string{"master gpu"}) {
		t.Fatalf("the master is started once through the ssh port, and no -O exit runs while no ctl socket exists: %v", got)
	}
	if err := os.WriteFile(m.ctlPath("gpu"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop()
	if m.wgCount() != 0 {
		t.Fatal("Run must return only after every host worker and hook joined")
	}
	if slices.IndexFunc(ssh.calls(), func(c string) bool {
		return strings.HasPrefix(c, "control ") && strings.HasSuffix(c, "-O exit gpu.invalid")
	}) < 0 {
		t.Fatalf("shutdown closes the master through the ssh port: %v", ssh.calls())
	}
	m.Apply([]hosts.HostCfg{{Name: "late", SSH: "late.invalid", SSHPort: 22, HerdrSession: "s"}})
	time.Sleep(100 * time.Millisecond)
	if _, ok := m.StatusOf("late"); ok || slices.Contains(ssh.calls(), "master late") {
		t.Fatal("no run is created after the loop stopped")
	}
	ran := false
	m.goTracked(func() { ran = true })
	if ran || m.wgCount() != 0 {
		t.Fatal("no tracked work starts after shutdown")
	}
}

func TestASecondRunDoesNotDialAgain(t *testing.T) {
	m, _, ssh, start := newLoopManager(t)
	stop := start()
	waitFor(t, "the first Run to start", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.started
	})
	second := make(chan struct{})
	go func() {
		m.Run(context.Background())
		close(second)
	}()
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("a second Run returns at once")
	}
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "connected", func() bool {
		st, _ := m.StatusOf("gpu")
		return st.Connected
	})
	stop()
	if n := len(slices.DeleteFunc(ssh.calls(), func(c string) bool { return c != "master gpu" })); n != 1 {
		t.Fatalf("one supervisor per host: %v", ssh.calls())
	}
}

func TestEitherReplayPortKeepsTheManagerOffTheWire(t *testing.T) {
	for _, c := range []struct {
		ssh  ports.Mode
		exec ports.HostExecPort
	}{{ports.ModeReplay, nil}, {ports.ModeLive, &denyExec{}}} {
		auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
		var exec ports.HostExecPort = c.exec
		if exec == nil {
			e := hostexec.New(hostexec.Config{LocalGeneration: auth.LocalGeneration(), Resolve: auth.Resolve})
			exec = e
		}
		ssh := &countingSSH{mode: c.ssh}
		m, err := New(Config{Auth: auth, Exec: exec, SSH: ssh, Slug: "replay2", HasSlug: true})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		joined := make(chan struct{})
		go func() {
			m.Run(ctx)
			close(joined)
		}()
		m.Apply([]hosts.HostCfg{gpuCfg()})
		time.Sleep(100 * time.Millisecond)
		st, _ := m.StatusOf("gpu")
		cancel()
		<-joined
		if st.Error != ReplayError || len(ssh.calls()) != 0 {
			t.Fatalf("ssh=%s: %+v %v", c.ssh, st, ssh.calls())
		}
	}
}

func TestAMasterThatExitsAtOnceIsReported(t *testing.T) {
	m, _ := newTestManagerNoLoop(t)
	m.cfg.SSH = hostexec.SSH{Program: "false"}
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(joined)
	}()
	defer func() {
		cancel()
		<-joined
	}()
	m.Apply([]hosts.HostCfg{gpuCfg()})
	waitFor(t, "error", func() bool {
		st, _ := m.StatusOf("gpu")
		return strings.Contains(st.Error, "ssh master exited immediately")
	})
}

func TestARunWithoutAMasterCountsAsExited(t *testing.T) {
	if !(&run{}).masterExited() {
		t.Fatal("no master is an exited master")
	}
}

func newLoopManager(t *testing.T) (*Manager, *recorder, *countingSSH, func() func()) {
	t.Helper()
	base, rec := newTestManagerNoLoop(t)
	ssh := &countingSSH{SSHPort: hostexec.SSH{}, mode: ports.ModeLive}
	base.cfg.SSH = ssh
	return base, rec, ssh, func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		joined := make(chan struct{})
		go func() {
			base.Run(ctx)
			close(joined)
		}()
		return func() {
			cancel()
			select {
			case <-joined:
			case <-time.After(15 * time.Second):
				t.Fatal("Run did not join")
			}
		}
	}
}

func (m *Manager) wgCount() int {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return 0
	case <-time.After(100 * time.Millisecond):
		return 1
	}
}
