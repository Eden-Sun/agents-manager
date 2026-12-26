package mgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Hooks interface {
	IsSharedHost(ctx context.Context, host string) bool
	HostChanged(ctx context.Context, fence ports.HostFence)
	HostConnected(ctx context.Context, host string)
	ForgetHostObservations(ctx context.Context, host string)
	HostRemoved(ctx context.Context, host string)
	SetLocalHerdrConnected(ok bool)
}

type NopHooks struct{}

func (NopHooks) IsSharedHost(context.Context, string) bool      { return false }
func (NopHooks) HostChanged(context.Context, ports.HostFence)   {}
func (NopHooks) HostConnected(context.Context, string)          {}
func (NopHooks) ForgetHostObservations(context.Context, string) {}
func (NopHooks) HostRemoved(context.Context, string)            {}
func (NopHooks) SetLocalHerdrConnected(bool)                    {}

type Timing struct {
	PingInterval    time.Duration
	BackoffMin      time.Duration
	BackoffMax      time.Duration
	MasterUpTimeout time.Duration
}

func (t Timing) withDefaults() Timing {
	if t.PingInterval <= 0 {
		t.PingInterval = 10 * time.Second
	}
	if t.BackoffMin <= 0 {
		t.BackoffMin = time.Second
	}
	if t.BackoffMax <= 0 {
		t.BackoffMax = 30 * time.Second
	}
	if t.MasterUpTimeout <= 0 {
		t.MasterUpTimeout = 20 * time.Second
	}
	return t
}

type Config struct {
	Auth    *hostauth.Manager
	Exec    ports.HostExecPort
	SSH     ports.SSHPort
	Local   *herdr.Client
	Slug    string
	HasSlug bool
	Hooks   Hooks
	Timing  Timing

	BringUpLocal func(context.Context)
}

type Manager struct {
	cfg    Config
	timing Timing
	auth   *hostauth.Manager
	ctx    context.Context
	cancel context.CancelFunc
	replay bool

	mu      sync.Mutex
	runs    map[string]*run
	local   localState
	started bool
	stopped bool
	wg      sync.WaitGroup
	ctlMu   sync.Mutex

	afterSpawn func(pid int)
	beforePing func()
}

type localState struct {
	mu        sync.Mutex
	connected bool
	err       string
}

type Status struct {
	Connected         bool
	Error             string
	DisconnectedSince string
}

const (
	LoopName    = "host-supervisor"
	ReplayError = "shadow 模式不連主機"
)

func New(cfg Config) (*Manager, error) {
	switch {
	case cfg.Auth == nil:
		return nil, errors.New("hosts/mgr: Auth is required (the daemon's only hostauth)")
	case cfg.Exec == nil:
		return nil, errors.New("hosts/mgr: Exec is required")
	case cfg.SSH == nil:
		return nil, errors.New("hosts/mgr: SSH is required")
	}
	if cfg.Hooks == nil {
		cfg.Hooks = NopHooks{}
	}
	m := &Manager{cfg: cfg, timing: cfg.Timing.withDefaults(), runs: map[string]*run{}, auth: cfg.Auth,
		replay: cfg.SSH.PortMode() == ports.ModeReplay || cfg.Exec.PortMode() == ports.ModeReplay}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	if err := cfg.Auth.SetHooks(hostauth.Hooks{
		Replaced: func(host string) {
			m.stopRun(host)
			m.cfg.Hooks.ForgetHostObservations(m.ctx, host)
		},
		Removed: func(host string) {
			m.stopRun(host)
			m.cfg.Hooks.HostRemoved(m.ctx, host)
		},
	}); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	for _, r := range m.runs {
		m.launchLocked(r)
	}
	m.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-m.ctx.Done():
	}
	m.Shutdown()
	m.wg.Wait()
}

func (m *Manager) launchLocked(r *run) {
	if m.replay || !m.started {
		return
	}
	m.wg.Add(1)
	go func() {
		defer gosafe.Recover("mgr.Manager.launchLocked")
		defer m.wg.Done()
		m.supervise(r.ctx, r)
	}()
}

func (m *Manager) goTracked(fn func()) {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer gosafe.Recover("mgr.Manager.goTracked")
		defer m.wg.Done()
		fn()
	}()
}

func (m *Manager) Authority() *hostauth.Manager { return m.auth }

func (m *Manager) Replay() bool { return m.replay }

func (m *Manager) ctlPath(name string) string {
	return filepath.Join(hosts.ShortDir(m.cfg.Slug, m.cfg.HasSlug), name+".ctl")
}

func (m *Manager) localSockPath(name string) string {
	return filepath.Join(hosts.ShortDir(m.cfg.Slug, m.cfg.HasSlug), name+".sock")
}

func (m *Manager) Apply(cfgs []hosts.HostCfg) []string {
	changed := m.auth.Apply(cfgs)
	for _, name := range changed {
		if fence, err := m.auth.CurrentFence(m.ctx, name); err == nil && fence != nil {
			m.startRun(name, fence.Generation)
		}
	}
	return changed
}

func (m *Manager) Remove(name string) bool {
	return m.auth.Remove(name)
}

func (m *Manager) Shutdown() {
	m.cancel()
	m.mu.Lock()
	m.stopped = true
	runs := m.runs
	m.runs = map[string]*run{}
	m.mu.Unlock()
	for _, r := range runs {
		r.cancel()
		m.killMaster(r)
	}
}

func (m *Manager) Client(name string) *herdr.Client {
	if name == hosts.LocalHost {
		return m.cfg.Local
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[name]; r != nil {
		return r.client
	}
	return nil
}

func (m *Manager) RemoteSocket(name string) (string, bool) {
	m.mu.Lock()
	r := m.runs[name]
	m.mu.Unlock()
	if r == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sock, r.sock != ""
}

func (m *Manager) StatusOf(name string) (Status, bool) {
	if name == hosts.LocalHost {
		m.local.mu.Lock()
		defer m.local.mu.Unlock()
		return Status{Connected: m.local.connected, Error: m.local.err}, true
	}
	m.mu.Lock()
	r := m.runs[name]
	m.mu.Unlock()
	if r == nil {
		return Status{}, false
	}
	return r.status(), true
}

func (m *Manager) Reconnect(ctx context.Context, name string) (connected bool, errMsg string, ok bool) {
	if m.replay && name == hosts.LocalHost {
		return false, ReplayError, true
	}
	if name == hosts.LocalHost {
		ok := m.pingLocal()
		if !ok && m.cfg.BringUpLocal != nil {
			m.cfg.BringUpLocal(ctx)
			ok = m.pingLocal()
		}
		m.cfg.Hooks.SetLocalHerdrConnected(ok)
		if fence, err := m.auth.Fence(ctx, name); err == nil && fence != nil {
			m.cfg.Hooks.HostChanged(ctx, *fence)
		}
		st, _ := m.StatusOf(hosts.LocalHost)
		return ok, st.Error, true
	}
	if m.replay {
		if _, ok := m.auth.Resolve(name); !ok {
			return false, "", false
		}
		return false, ReplayError, true
	}
	fence, ok := m.auth.Reconnect(name)
	if !ok {
		return false, "", false
	}
	m.stopRun(name)
	r := m.startRun(name, fence.Generation)
	if r == nil {
		return false, "", false
	}
	return m.waitForConnection(ctx, r)
}

func (m *Manager) pingLocal() bool {
	ok := false
	var msg string
	if m.cfg.Local == nil {
		msg = "local herdr client not configured"
	} else if _, err := m.cfg.Local.Ping(); err != nil {
		msg = "local herdr ping failed"
	} else {
		ok = true
	}
	m.local.mu.Lock()
	defer m.local.mu.Unlock()
	m.local.connected = ok
	m.local.err = msg
	return ok
}

func (m *Manager) waitForConnection(ctx context.Context, r *run) (bool, string, bool) {
	deadline := time.Now().Add(m.timing.MasterUpTimeout + 15*time.Second)
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err().Error(), true
		case <-time.After(250 * time.Millisecond):
		}
		if r.isConnected() {
			return true, "", true
		}
		errMsg := r.errorString()
		if errMsg != "" || time.Now().After(deadline) {
			if errMsg == "" {
				errMsg = "still connecting"
			}
			return false, errMsg, true
		}
	}
}

func (m *Manager) startRun(name string, gen uint64) *run {
	entry, ok := m.auth.Resolve(name)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	r := &run{
		name:      name,
		cfg:       entry.Cfg,
		gen:       gen,
		ctx:       ctx,
		cancel:    cancel,
		downSince: db.Now(),
	}
	if m.replay {
		r.err = ReplayError
	} else {
		r.client = herdr.NewClient(m.localSockPath(name))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		cancel()
		return nil
	}
	m.runs[name] = r
	m.launchLocked(r)
	return r
}

func (m *Manager) stopRun(name string) {
	m.mu.Lock()
	r := m.runs[name]
	delete(m.runs, name)
	m.mu.Unlock()
	if r == nil {
		return
	}
	r.cancel()
	m.killMaster(r)
}

func (m *Manager) isCurrent(ctx context.Context, r *run) bool {
	if ctx.Err() != nil {
		return false
	}
	fence, err := m.auth.CurrentFence(ctx, r.name)
	return err == nil && fence != nil && fence.Generation == r.gen
}

func (m *Manager) publish(ctx context.Context, r *run) {
	fence, err := m.auth.Fence(ctx, r.name)
	if err != nil || fence == nil || fence.Generation != r.gen {
		return
	}
	m.cfg.Hooks.HostChanged(ctx, *fence)
}

func (m *Manager) supervise(ctx context.Context, r *run) {
	backoff := m.timing.BackoffMin
	for {
		if !m.isCurrent(ctx, r) {
			return
		}
		err := m.connectOnce(ctx, r)
		if err == nil {
			backoff = m.timing.BackoffMin
			if m.runConnected(ctx, r) {
				return
			}
		} else {
			if !m.isCurrent(ctx, r) {
				return
			}
			slog.Warn("host connect failed", "host", r.name, "error", err)
			r.markDown()
			r.setError(err.Error())
			m.publish(ctx, r)
		}
		if !m.isCurrent(ctx, r) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, m.timing.BackoffMax)
	}
}

func (m *Manager) runConnected(ctx context.Context, r *run) bool {
	r.markUp()
	m.publish(ctx, r)
	postCtx, cancelPost := context.WithCancel(ctx)
	defer cancelPost()
	m.goTracked(func() { m.cfg.Hooks.HostConnected(postCtx, r.name) })

	for {
		select {
		case <-ctx.Done():
			m.killOwnMaster(r)
			return true
		case <-time.After(m.timing.PingInterval):
		}
		if !m.isCurrent(ctx, r) {
			m.killOwnMaster(r)
			return true
		}
		if r.masterExited() {
			r.setError("ssh master exited")
			break
		}
		if _, err := r.client.Ping(); err != nil {
			r.setError(fmt.Sprintf("ping failed: %v", err))
			break
		}
	}
	cancelPost()
	slog.Warn("host connection lost", "host", r.name, "error", r.errorString())
	r.markDown()
	m.killMaster(r)
	m.publish(ctx, r)
	return false
}

func (m *Manager) connectOnce(ctx context.Context, r *run) error {
	sock, err := m.ensureRemoteSession(ctx, r)
	if err != nil {
		return err
	}
	return m.startMaster(ctx, r, sock)
}

func (m *Manager) ensureRemoteSession(ctx context.Context, r *run) (string, error) {
	fence, err := m.auth.Fence(ctx, r.name)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("host %s is no longer configured", r.name)
	}
	if fence.Generation != r.gen {
		return "", fmt.Errorf("host %s moved to a newer connection", r.name)
	}
	hostFence := ports.HostFence{HostID: fence.HostID, Generation: fence.Generation}
	if _, err := m.auth.RecordSession(ctx, hostFence, "", netip.Addr{}); err != nil {
		return "", err
	}
	shared := m.cfg.Hooks.IsSharedHost(ctx, r.name)
	script := hosts.RemotePathPrefix(r.cfg.RemotePath) + hosts.RemoteSessionScript(r.cfg, shared)
	res, err := m.cfg.Exec.Exec(ports.WithExecBudget(ctx, hosts.RemoteSessionTimeout), hostFence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("ssh %s failed (exit %d): %s", r.cfg.SSH, res.ExitCode, stderrOrNone(res.Stderr))
	}
	s := hosts.ParseRemoteSession(res.Stdout)
	if s.Home != "" {
		if _, err := m.auth.RecordSession(ctx, hostFence, s.Home, netip.Addr{}); err != nil {
			return "", err
		}
	}
	if s.Sock == "" {
		return "", fmt.Errorf("could not determine remote herdr socket path; is herdr on the remote PATH? (remote_path)\n%s", res.Stdout)
	}
	if !s.OK {
		return "", fmt.Errorf("remote herdr session `%s` did not come up (mode %s):\n%s", r.cfg.HerdrSession, s.Mode, strings.TrimSpace(res.Stdout))
	}
	if _, err := m.auth.RecordSession(ctx, hostFence, "", s.SSHSource); err != nil {
		return "", err
	}
	slog.Info("remote session ensured", "host", r.name, "session", r.cfg.HerdrSession, "socket", s.Sock, "mode", s.Mode)
	return s.Sock, nil
}

func stderrOrNone(s string) string {
	if t := strings.TrimSpace(s); t != "" {
		return t
	}
	return "no stderr"
}

func (m *Manager) ControlForward(ctx context.Context, name, op string, local, remote uint16) error {
	if m.replay {
		return errors.New(ReplayError)
	}
	entry, ok := m.auth.Resolve(name)
	if !ok || name == hosts.LocalHost {
		return fmt.Errorf("port forwarding is only for remote hosts")
	}
	ctl := m.ctlPath(name)
	if _, err := os.Stat(ctl); err != nil {
		if op == "cancel" {
			return nil
		}
		return fmt.Errorf("host %s has no SSH master", name)
	}
	return m.runControl(ctx, entry.Cfg, ctl, []string{"-O", op, "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", local, remote)}, 10*time.Second, name, op)
}

func (m *Manager) WaitFor(ctx context.Context, name string) (bool, string, bool) {
	m.mu.Lock()
	r := m.runs[name]
	m.mu.Unlock()
	if r == nil {
		return false, "", false
	}
	return m.waitForConnection(ctx, r)
}
