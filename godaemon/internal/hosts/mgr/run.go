package mgr

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const maxForwardedSockPath = 100

type master struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (mp *master) exited() bool {
	select {
	case <-mp.done:
		return true
	default:
		return false
	}
}

type run struct {
	name   string
	cfg    hosts.HostCfg
	gen    uint64
	cancel context.CancelFunc
	client *herdr.Client

	mu        sync.Mutex
	master    *master
	connected bool
	err       string
	downSince string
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
	return mp == nil || mp.exited()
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

func (r *run) takeMaster() *master {
	r.mu.Lock()
	defer r.mu.Unlock()
	mp := r.master
	r.master = nil
	return mp
}

func (r *run) setMaster(mp *master) {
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
	cmd := exec.Command("ssh", args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("spawn ssh master: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn ssh master: %w", err)
	}
	mp := &master{cmd: cmd, done: make(chan struct{})}
	go func() {
		logMasterStderr(r.name, stderr)
		_ = cmd.Wait()
		close(mp.done)
	}()
	r.setMaster(mp)

	deadline := time.Now().Add(m.timing.MasterUpTimeout)
	for {
		if mp.exited() {
			return fmt.Errorf("ssh master exited immediately; check credentials and the ssh target")
		}
		if _, err := r.client.Ping(); err == nil {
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
			m.killMaster(r)
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			m.killMaster(r)
			return fmt.Errorf("herdr did not answer over the forwarded socket within %v", m.timing.MasterUpTimeout)
		}
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func logMasterStderr(host string, r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if line := sc.Text(); line != "" {
			slog.Warn("ssh master", "host", host, "line", line)
		}
	}
}

func (m *Manager) killMaster(r *run) {
	r.client.SetRelay(nil)
	ctl := m.ctlPath(r.name)
	if _, err := os.Stat(ctl); err == nil {
		octx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		args := append(m.sshCtl(r.cfg, ctl), "-O", "exit", r.cfg.SSH)
		_ = exec.CommandContext(octx, "ssh", args...).Run()
		cancel()
	}
	if mp := r.takeMaster(); mp != nil {
		_ = mp.cmd.Process.Kill()
		select {
		case <-mp.done:
		case <-time.After(5 * time.Second):
		}
	}
	_ = os.Remove(ctl)
	_ = os.Remove(m.localSockPath(r.name))
}

func runControl(ctx context.Context, cfg hosts.HostCfg, ctl string, extra []string, timeout time.Duration, name, op string) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append(append([]string{"-S", ctl}, extra...), hosts.SSHArgs(cfg)...)
	args = append(args, cfg.SSH)
	cmd := exec.CommandContext(cctx, "ssh", args...)
	out, err := cmd.CombinedOutput()
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("ssh -O %s to %s timed out", op, name)
	}
	if err != nil {
		return fmt.Errorf("ssh -O %s to %s failed: %s", op, name, strings.TrimSpace(string(out)))
	}
	return nil
}
