package hostauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const generationSpan = 1 << 24

const homeProbe = `printf '%s\nAM_SSH_CONNECTION=%s\n' "$HOME" "${SSH_CONNECTION:-}"`

const sourcePrefix = "AM_SSH_CONNECTION="

var connections atomic.Uint64

type conn struct {
	name string
	cfg  *hosts.HostCfg
	base uint64
	gate sync.RWMutex

	generation uint64
	retiring   bool
	tickets    uint64
	published  uint64
	home       string
	sshSource  netip.Addr
}

func newConn(name string, cfg *hosts.HostCfg) *conn {
	base := connections.Add(1) * generationSpan
	return &conn{name: name, cfg: cfg, base: base, generation: base}
}

func (c *conn) owns(fence ports.HostFence) bool {
	return fence.Generation >= c.base && fence.Generation-c.base < generationSpan
}

type Hooks struct {
	Replaced func(host string)
	Removed  func(host string)
}

type Manager struct {
	hooks Hooks
	mu    sync.Mutex
	conns map[string]*conn
	exec  ports.HostExecPort
}

var _ ports.HostAuthority = (*Manager)(nil)

func New(localHome string, hooks Hooks) *Manager {
	local := newConn(hosts.LocalHost, nil)
	local.home = localHome
	if local.home == "" {
		local.home = "/tmp"
	}
	return &Manager{hooks: hooks, conns: map[string]*conn{hosts.LocalHost: local}}
}

func (m *Manager) PortMode() ports.Mode { return ports.ModeLive }

func (m *Manager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.conns))
	for name, c := range m.conns {
		if !c.retiring {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (m *Manager) SetExec(exec ports.HostExecPort) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exec = exec
}

func (m *Manager) LocalGeneration() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns[hosts.LocalHost].generation
}

func (m *Manager) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[host]
	if c == nil || c.retiring || c.cfg == nil {
		return hostexec.HostEntry{}, false
	}
	return hostexec.HostEntry{Cfg: cloneCfg(*c.cfg), Generation: c.generation}, true
}

func (m *Manager) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[host]
	if c == nil || c.retiring {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: c.generation}, nil
}

func (m *Manager) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[host]
	if c == nil || c.retiring {
		return nil, nil
	}
	c.tickets++
	return &ports.HostFence{HostID: host, Generation: c.generation, Ticket: c.tickets}, nil
}

func (m *Manager) FenceForGeneration(ctx context.Context, host ports.HostID, generation uint64) (*ports.HostFence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.currentLocked(ports.HostFence{HostID: host, Generation: generation})
	if c == nil {
		return nil, nil
	}
	c.tickets++
	return &ports.HostFence{HostID: host, Generation: generation, Ticket: c.tickets}, nil
}

func (m *Manager) currentLocked(fence ports.HostFence) *conn {
	c := m.conns[fence.HostID]
	if c == nil || c.retiring || c.generation != fence.Generation {
		return nil
	}
	return c
}

func (m *Manager) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentLocked(fence) != nil, nil
}

func (m *Manager) ClaimPublish(ctx context.Context, fence ports.HostFence) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[fence.HostID]
	if c == nil || !c.owns(fence) || c.published >= fence.Ticket {
		return false, nil
	}
	c.published = fence.Ticket
	return true, nil
}

func (m *Manager) connOf(fence ports.HostFence) (*conn, ports.HostExecPort) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[fence.HostID]
	if c == nil || !c.owns(fence) {
		return nil, nil
	}
	return c, m.exec
}

func (m *Manager) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c, exec := m.connOf(fence)
	if c == nil {
		return "", ports.NewPortError(ports.PortConflict, "stale host fence for "+fence.HostID)
	}
	m.mu.Lock()
	home := c.home
	m.mu.Unlock()
	if home != "" {
		return home, nil
	}
	home, source, err := probeHome(ctx, exec, fence)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil || errors.Is(err, errEmptyHome) {
		c.sshSource = source
	}
	if err != nil {
		return "", ports.NewPortErrorCause(ports.PortUnavailable, "remote HOME for host `"+fence.HostID+"` is unreadable", err)
	}
	c.home = home
	return home, nil
}

var errEmptyHome = errors.New("remote $HOME is empty")

func probeHome(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence) (string, netip.Addr, error) {
	if exec == nil {
		return "", netip.Addr{}, errors.New("host exec port not configured")
	}
	res, err := exec.Exec(ctx, fence, homeProbe, nil)
	if err != nil {
		return "", netip.Addr{}, err
	}
	if res.ExitCode != 0 {
		return "", netip.Addr{}, fmt.Errorf("ssh exited %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	lines := strings.Split(res.Stdout, "\n")
	var source netip.Addr
	for _, line := range lines[1:] {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), sourcePrefix); ok {
			source, _ = hosts.ParseSSHConnection(value)
			break
		}
	}
	home := strings.TrimSpace(lines[0])
	if home == "" {
		return "", source, errEmptyHome
	}
	return home, source, nil
}

func (m *Manager) RecordSession(ctx context.Context, fence ports.HostFence, home string, source netip.Addr) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.currentLocked(fence)
	if c == nil {
		return false, nil
	}
	if home != "" {
		c.home = home
	}
	c.sshSource = source
	return true, nil
}

func (m *Manager) DaemonURL(_ context.Context, fence ports.HostFence, port uint16) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.conns[fence.HostID]
	if c == nil || !c.owns(fence) {
		return "", false
	}
	if c.cfg != nil && c.cfg.DaemonURL != nil && *c.cfg.DaemonURL != "" {
		return *c.cfg.DaemonURL, true
	}
	if !c.sshSource.IsValid() {
		return "", false
	}
	return "http://" + netip.AddrPortFrom(c.sshSource, port).String(), true
}

func (m *Manager) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	c, _ := m.connOf(fence)
	if c == nil {
		return false, ctx.Err()
	}
	c.gate.RLock()
	defer c.gate.RUnlock()
	current, err := m.IsCurrent(ctx, fence)
	if err != nil || !current {
		return false, err
	}
	return true, fn(ctx)
}

func (m *Manager) lookup(name string) *conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns[name]
}

func (m *Manager) retire(c *conn, drop bool) bool {
	c.gate.Lock()
	defer c.gate.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns[c.name] != c {
		return false
	}
	c.retiring = true
	c.generation++
	if drop {
		delete(m.conns, c.name)
	}
	return true
}

func (m *Manager) Apply(cfgs []hosts.HostCfg) []string {
	wanted := map[string]bool{}
	for _, h := range cfgs {
		wanted[h.Name] = true
	}
	m.mu.Lock()
	var gone []string
	for name, c := range m.conns {
		if c.cfg != nil && !wanted[name] {
			gone = append(gone, name)
		}
	}
	m.mu.Unlock()
	slices.Sort(gone)
	for _, name := range gone {
		m.Remove(name)
	}
	var changed []string
	for _, h := range cfgs {
		if h.Name == hosts.LocalHost {
			slog.Warn("[[hosts]] 不能叫 `local`（那是本機）；忽略這一列", "host", h.Name)
			continue
		}
		cur := m.lookup(h.Name)
		if cur != nil && !hosts.CfgDiffers(*cur.cfg, h) {
			continue
		}
		if cur != nil {
			m.retire(cur, false)
		}
		cfg := cloneCfg(h)
		next := newConn(h.Name, &cfg)
		m.mu.Lock()
		_, replaced := m.conns[h.Name]
		m.conns[h.Name] = next
		m.mu.Unlock()
		if replaced && m.hooks.Replaced != nil {
			m.hooks.Replaced(h.Name)
		}
		changed = append(changed, h.Name)
	}
	return changed
}

func (m *Manager) Remove(name string) bool {
	c := m.lookup(name)
	if c == nil || c.cfg == nil || !m.retire(c, true) {
		return false
	}
	if m.hooks.Removed != nil {
		m.hooks.Removed(name)
	}
	return true
}

func (m *Manager) Reconnect(name string) (ports.HostFence, bool) {
	c := m.lookup(name)
	if c == nil {
		return ports.HostFence{}, false
	}
	if c.cfg != nil {
		c.gate.Lock()
		defer c.gate.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns[name] != c || c.retiring {
		return ports.HostFence{}, false
	}
	if c.cfg != nil {
		c.generation++
	}
	return ports.HostFence{HostID: name, Generation: c.generation}, true
}

func cloneCfg(h hosts.HostCfg) hosts.HostCfg {
	h.SSHOpts = slices.Clone(h.SSHOpts)
	if h.DaemonURL != nil {
		url := strings.Clone(*h.DaemonURL)
		h.DaemonURL = &url
	}
	return h
}

func (m *Manager) CachedHome(host ports.HostID) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conns[host]
	if !ok || c.retiring || c.home == "" {
		return "", false
	}
	return c.home, true
}
