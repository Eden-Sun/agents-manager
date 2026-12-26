package mgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const maxForwardedSockPath = 100

type run struct {
	name   string
	cfg    hosts.HostCfg
	gen    uint64
	ctx    context.Context
	cancel context.CancelFunc
	client *herdr.Client

	mu        sync.Mutex
	master    ports.SSHMaster
	connected bool
	err       string
	downSince string
	sock      string
}

func (r *run) setSock(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sock = path
}

func (r *run) markUp() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connected = true
	r.err = ""
	r.downSince = ""
}

func (r *run) markDown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connected = false
	if r.downSince == "" {
		r.downSince = db.Now()
	}
}

func (r *run) setError(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = msg
}

func (r *run) errorString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

func (r *run) isConnected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connected
}

func (r *run) masterExited() bool {
	r.mu.Lock()
	mp := r.master
	r.mu.Unlock()
	if mp == nil {
		return true
	}
	select {
	case <-mp.Done():
		return true
	default:
		return false
	}
}

func (r *run) status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := Status{Connected: r.connected, Error: r.err}
	if !r.connected {
		st.DisconnectedSince = r.downSince
	}
	return st
}

func (r *run) takeMaster() ports.SSHMaster {
	r.mu.Lock()
	defer r.mu.Unlock()
	mp := r.master
	r.master = nil
	return mp
}

func (r *run) setMaster(mp ports.SSHMaster) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.master = mp
}

func (m *Manager) sshCtl(cfg hosts.HostCfg, ctl string) []string {
	return append([]string{"-S", ctl}, hosts.SSHArgs(cfg)...)
}

func (m *Manager) startMaster(ctx context.Context, r *run, remoteSock string) error {
	dir := hosts.ShortDir(m.cfg.Slug, m.cfg.HasSlug)
	if err := hosts.EnsurePrivateDir(dir); err != nil {
		return err
	}
	ctl := m.ctlPath(r.name)
	local := m.localSockPath(r.name)
	if len(local) > maxForwardedSockPath {
		return fmt.Errorf("forwarded socket path is too long for AF_UNIX: %s", local)
	}
	m.killMaster(r)

	opts := m.sshCtl(r.cfg, ctl)
	args := append([]string{"-N", "-M"}, opts...)
	args = append(args, "-o", "ExitOnForwardFailure=yes", "-o", "StreamLocalBindUnlink=yes", "-L", local+":"+remoteSock, r.cfg.SSH)
	if err := ctx.Err(); err != nil {
		return err
	}
	mp, err := m.cfg.SSH.StartMaster(ctx, r.name, args)
	if err != nil {
		return err
	}
	if m.afterSpawn != nil {
		m.afterSpawn(mp.Pid())
	}
	r.setMaster(mp)
	if err := ctx.Err(); err != nil {
		m.killOwnMaster(r)
		return err
	}

	deadline := time.Now().Add(m.timing.MasterUpTimeout)
	for {
		if r.masterExited() {
			return fmt.Errorf("ssh master exited immediately; check credentials and the ssh target")
		}
		if m.beforePing != nil {
			m.beforePing()
		}
		if _, err := r.client.Ping(); err == nil {
			if err := ctx.Err(); err != nil {
				m.killOwnMaster(r)
				return err
			}
			r.setSock(remoteSock)
			slog.Info("ssh master up; herdr ping ok", "host", r.name, "socket", local)
			r.client.SetRelay(herdr.NewRelay(herdr.SSHArgv(opts, r.cfg.SSH, remoteSock)))
			r.client.SetObserveRemote(&herdr.RemoteObserve{
				SSHOpts:    opts,
				Target:     r.cfg.SSH,
				RemoteSock: remoteSock,
				PathPrefix: hosts.RemotePathPrefix(r.cfg.RemotePath),
			})
			return nil
		}
		if ctx.Err() != nil {
			m.killOwnMaster(r)
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			m.killOwnMaster(r)
			return fmt.Errorf("herdr did not answer over the forwarded socket within %v", m.timing.MasterUpTimeout)
		}
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (m *Manager) killMaster(r *run) {
	if m.replay {
		m.killOwnMaster(r)
		return
	}
	r.client.SetRelay(nil)
	m.ctlMu.Lock()
	defer m.ctlMu.Unlock()
	if !m.ownsHostPaths(r) {
		m.killOwnMaster(r)
		return
	}
	ctl := m.ctlPath(r.name)
	if _, err := os.Stat(ctl); err == nil {
		octx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		args := append(m.sshCtl(r.cfg, ctl), "-O", "exit", r.cfg.SSH)
		_, _ = m.cfg.SSH.Control(octx, args)
		cancel()
	}
	m.killOwnMaster(r)
	_ = os.Remove(ctl)
	_ = os.Remove(m.localSockPath(r.name))
}

func (m *Manager) ownsHostPaths(r *run) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.runs[r.name]
	return cur == nil || cur == r
}

func (m *Manager) killOwnMaster(r *run) {
	mp := r.takeMaster()
	if mp == nil {
		return
	}
	mp.Kill()
}

func (m *Manager) runControl(ctx context.Context, cfg hosts.HostCfg, ctl string, extra []string, timeout time.Duration, name, op string) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append(append([]string{"-S", ctl}, extra...), hosts.SSHArgs(cfg)...)
	args = append(args, cfg.SSH)
	out, err := m.cfg.SSH.Control(cctx, args)
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("ssh -O %s to %s timed out", op, name)
	}
	if err != nil {
		return fmt.Errorf("ssh -O %s to %s failed: %s", op, name, strings.TrimSpace(string(out)))
	}
	return nil
}
