package mgr

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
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
	LocalHome string
	LocalFS   ports.LocalFS
	Local     *herdr.Client
	Slug      string
	HasSlug   bool
	Hooks     Hooks
	Timing    Timing
}

type Manager struct {
	cfg    Config
	timing Timing
	auth   *hostauth.Manager
	exec   *hostexec.Port
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	runs  map[string]*run
	local localState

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

func New(cfg Config) *Manager {
	if cfg.Hooks == nil {
		cfg.Hooks = NopHooks{}
	}
	m := &Manager{cfg: cfg, timing: cfg.Timing.withDefaults(), runs: map[string]*run{}}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.auth = hostauth.New(cfg.LocalHome, hostauth.Hooks{
		Replaced: func(host string) {
			m.stopRun(host)
			m.cfg.Hooks.ForgetHostObservations(m.ctx, host)
		},
		Removed: func(host string) {
			m.stopRun(host)
			m.cfg.Hooks.HostRemoved(m.ctx, host)
		},
	})
	m.exec = hostexec.New(hostexec.Config{Local: cfg.LocalFS, LocalGeneration: m.auth.LocalGeneration(), Resolve: m.auth.Resolve})
	m.auth.SetExec(m.exec)
	return m
}

func (m *Manager) Authority() *hostauth.Manager { return m.auth }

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
	if name == hosts.LocalHost {
		ok := m.pingLocal()
		m.cfg.Hooks.SetLocalHerdrConnected(ok)
		if fence, err := m.auth.Fence(ctx, name); err == nil && fence != nil {
			m.cfg.Hooks.HostChanged(ctx, *fence)
		}
		st, _ := m.StatusOf(hosts.LocalHost)
		return ok, st.Error, true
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
		cancel:    cancel,
		client:    herdr.NewClient(m.localSockPath(name)),
		downSince: db.Now(),
	}
	m.mu.Lock()
	m.runs[name] = r
	m.mu.Unlock()
	go m.supervise(ctx, r)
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
	go m.cfg.Hooks.HostConnected(postCtx, r.name)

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
	hostFence := ports.HostFence{HostID: fence.HostID, Generation: fence.Generation}
	if _, err := m.auth.RecordSession(ctx, hostFence, "", netip.Addr{}); err != nil {
		return "", err
	}
	shared := m.cfg.Hooks.IsSharedHost(ctx, r.name)
	script := hosts.RemotePathPrefix(r.cfg.RemotePath) + hosts.RemoteSessionScript(r.cfg, shared)
	res, err := m.exec.Exec(ports.WithExecBudget(ctx, hosts.RemoteSessionTimeout), hostFence, script, nil)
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
	return runControl(ctx, entry.Cfg, ctl, []string{"-O", op, "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", local, remote)}, 10*time.Second, name, op)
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
