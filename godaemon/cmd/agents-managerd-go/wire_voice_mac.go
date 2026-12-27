package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/leftover"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	callMacTick    = 10 * time.Second
	callMacExec    = 20 * time.Second
	callMacLabel   = "am-voice-call"
	callMacEnter   = 200 * time.Millisecond
	callMacForward = 12 * time.Second
	callMacPoll    = 50 * time.Millisecond
	callMacSockMax = 100
	callMacKernel  = "Darwin"
	callMacMask    = "0177"
)

type callAudioByHost struct {
	host  *callHost
	local *voicecall.ALSA
	mac   *voicecall.Mac
}

func (a callAudioByHost) HostOf(ctx context.Context, id string) (string, error) {
	return a.host.hostOf(ctx, id)
}

func (a callAudioByHost) Ready(botID string) bool {
	host, err := a.host.hostOf(context.Background(), botID)
	return err != nil || host != tools.LocalHost || a.local.Ready()
}

func (a callAudioByHost) Open(ctx context.Context, owner voicecall.Owner, pid int) (voicecall.Device, error) {
	host, err := a.host.hostOf(ctx, owner.BotID)
	if err != nil {
		slog.Warn("voice call: the bot's host could not be read, the call is refused", "bot", owner.BotID, "error", err)
		return nil, &voicecall.Refusal{Reason: voicecall.EndRefused}
	}
	if host != tools.LocalHost {
		return a.mac.Open(ctx, host, owner, pid)
	}
	return a.local.Open(ctx, owner, pid)
}

var errCallBotGone = errors.New("the bot or its project is gone")

func (h *callHost) hostOf(ctx context.Context, botID string) (string, error) {
	_, project, _, _, err := h.load(ctx, botID)
	if err != nil {
		return "", err
	}
	if project == nil {
		return "", errCallBotGone
	}
	return project.Host, nil
}

type macKernel struct {
	generation uint64
	mac        bool
}

type macHosts struct {
	c       *core
	tunnels ports.SSHPort

	mu      sync.Mutex
	kernels map[string]macKernel
	hidden  map[string]func()
}

var _ voicecall.MacHost = (*macHosts)(nil)

func (m *macHosts) isMac(host string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.kernels[host].mac
}

func (m *macHosts) Known(host string) (connected, configured bool) {
	if _, configured = m.c.hosts.auth.Resolve(host); !configured {
		return false, false
	}
	st, ok := m.c.hosts.conns.mgr.StatusOf(host)
	return ok && st.Connected, true
}

func (m *macHosts) fence(ctx context.Context, host string) (ports.HostFence, error) {
	fence, err := m.c.hosts.auth.CurrentFence(ctx, host)
	if err == nil && fence == nil {
		err = fmt.Errorf("host %s is not configured", host)
	}
	if err != nil {
		return ports.HostFence{}, err
	}
	return *fence, nil
}

func (m *macHosts) Exec(ctx context.Context, host, script string, stdin []byte) (int, string, error) {
	fence, err := m.fence(ctx, host)
	if err != nil {
		return 0, "", err
	}
	res, err := m.c.rt.HostExec.Exec(ports.WithExecBudget(ctx, callMacExec), fence, script, stdin)
	return res.ExitCode, string(res.Stdout), err
}

func (m *macHosts) session(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	fence, err := m.fence(ctx, host)
	if err != nil {
		return fence, "", err
	}
	session, ok := m.c.hosts.sessions.SessionForHost(host)
	if !ok || session == "" {
		return fence, "", fmt.Errorf("host %s has no Herdr session", host)
	}
	return fence, session, nil
}

func (m *macHosts) OpenPane(ctx context.Context, host string) (workspace, pane string, err error) {
	return m.openHidden(ctx, host, callMacLabel)
}

func (m *macHosts) openHidden(ctx context.Context, host, label string) (workspace, pane string, err error) {
	fence, session, err := m.session(ctx, host)
	if err != nil {
		return "", "", err
	}
	home, err := m.c.hosts.auth.Home(ctx, fence)
	if err != nil {
		return "", "", err
	}
	socket, err := m.c.rt.HerdrPort.ProbeSocket(ctx, fence, session)
	if err == nil && socket == "" {
		err = fmt.Errorf("the Herdr socket of host %s is not known", host)
	}
	if err != nil {
		return "", "", err
	}
	ws, p, err := m.c.rt.HerdrPort.WorkspaceCreate(ctx, fence, session, home, label, nil)
	if err != nil {
		return "", "", err
	}
	release := m.c.lcPoll.probes.Register(ctx, socket, ws.ID)
	m.mu.Lock()
	if m.hidden == nil {
		m.hidden = map[string]func(){}
	}
	m.hidden[host+"\x00"+ws.ID] = release
	m.mu.Unlock()
	return ws.ID, p.ID, nil
}

func (m *macHosts) Type(ctx context.Context, host, pane, line string) error {
	fence, session, err := m.session(ctx, host)
	if err != nil {
		return err
	}
	if err := m.c.rt.HerdrPort.PaneSendText(ctx, fence, session, pane, line); err != nil {
		return err
	}
	if err := m.c.rt.Clock.Sleep(ctx, callMacEnter); err != nil {
		return err
	}
	return m.c.rt.HerdrPort.PaneSendKeys(ctx, fence, session, pane, []string{"Enter"})
}

func (m *macHosts) ClosePane(ctx context.Context, host, workspace string) error {
	return m.closeHidden(ctx, host, workspace, callMacLabel)
}

func (m *macHosts) closeHidden(ctx context.Context, host, workspace, label string) error {
	fence, session, err := m.session(ctx, host)
	if err != nil {
		return err
	}
	list, err := m.c.rt.HerdrPort.WorkspaceList(ctx, fence, session)
	if err != nil {
		return err
	}
	switch ours, open := hiddenWorkspace(list, workspace, label); {
	case open && !ours:
		slog.Warn("voice call: the recorded hidden workspace now belongs to something else and is left alone", "host", host, "workspace", workspace)
	case open:
		if err := m.c.rt.HerdrPort.WorkspaceClose(ctx, fence, session, workspace); err != nil {
			return err
		}
	}
	m.closed(ctx, host, fence, session, workspace)
	return nil
}

func callWorkspace(list []ports.HerdrWorkspaceInfo, id string) (ours, open bool) {
	return hiddenWorkspace(list, id, callMacLabel)
}

func hiddenWorkspace(list []ports.HerdrWorkspaceInfo, id, label string) (ours, open bool) {
	i := slices.IndexFunc(list, func(w ports.HerdrWorkspaceInfo) bool { return w.ID == id })
	return i >= 0 && list[i].Label == label, i >= 0
}

func (m *macHosts) SweepPanes(ctx context.Context, host string) error {
	return m.sweepHidden(ctx, host, callMacLabel)
}

func (m *macHosts) sweepHidden(ctx context.Context, host, label string) error {
	fence, session, err := m.session(ctx, host)
	if err != nil {
		return err
	}
	list, err := m.c.rt.HerdrPort.WorkspaceList(ctx, fence, session)
	if err != nil {
		return err
	}
	for _, w := range list {
		if w.Label != label {
			continue
		}
		slog.Info("voice call: closing a hidden workspace left on the Mac", "host", host, "label", label, "workspace", w.ID)
		if cerr := m.c.rt.HerdrPort.WorkspaceClose(ctx, fence, session, w.ID); cerr != nil {
			err = errors.Join(err, cerr)
			continue
		}
		m.closed(ctx, host, fence, session, w.ID)
	}
	return err
}

func (m *macHosts) closed(ctx context.Context, host string, fence ports.HostFence, session ports.SessionID, workspace string) {
	if socket, err := m.c.rt.HerdrPort.ProbeSocket(ctx, fence, session); err == nil && socket != "" {
		m.c.lcPoll.probes.Closed(ctx, socket, workspace)
	}
	key := host + "\x00" + workspace
	m.mu.Lock()
	release := m.hidden[key]
	delete(m.hidden, key)
	m.mu.Unlock()
	if release != nil {
		release()
	}
}

func (m *macHosts) BotPane(ctx context.Context, owner voicecall.Owner) (pane, socket string, err error) {
	at, _, run, err := voiceCallBots{m.c}.pane(ctx, owner.BotID, owner.RunID)
	if err != nil {
		return "", "", err
	}
	socket, ok := m.c.hosts.conns.mgr.RemoteSocket(at.fence.HostID)
	if session, known := m.c.hosts.sessions.SessionForHost(at.fence.HostID); !ok || !known || session != at.session {
		return "", "", errors.New("the bot's Herdr session on the Mac is not known")
	}
	return *run.PaneID, socket, nil
}

type macTunnel struct {
	path   string
	master ports.SSHMaster
	once   sync.Once
}

func (t *macTunnel) Mark() string {
	pid := t.master.Pid()
	return strconv.Itoa(pid) + ":" + procStart(pid) + ":" + t.path
}

func procStart(pid int) string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	i := strings.LastIndex(string(raw), ") ")
	if i < 0 {
		return ""
	}
	f := strings.Fields(string(raw)[i+2:])
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

func (m *macHosts) EndTunnel(mark string) { endCallTunnel(mark) }

func endCallTunnel(mark string) {
	part := strings.SplitN(mark, ":", 3)
	if len(part) != 3 {
		return
	}
	pid, err := strconv.Atoi(part[0])
	if err != nil || pid <= 1 || pid == os.Getpid() || part[1] == "" || procStart(pid) != part[1] {
		return
	}
	raw, err := os.ReadFile("/proc/" + part[0] + "/cmdline")
	if err != nil || !isCallTunnel(strings.Split(string(raw), "\x00"), []string{part[2]}) {
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		slog.Info("voice call: stopping the call tunnel left by an earlier daemon", "pid", pid)
		_ = proc.Kill()
	}
	if strings.HasPrefix(filepath.Base(part[2]), "call-") && strings.HasSuffix(part[2], ".sock") {
		_ = os.Remove(part[2])
	}
}

func (m *macHosts) Tunnel(ctx context.Context, host, socket string) (voicecall.MacTunnel, error) {
	entry, ok := m.c.hosts.auth.Resolve(host)
	if !ok {
		return nil, fmt.Errorf("host %s is not configured", host)
	}
	return openCallTunnel(ctx, m.tunnels, entry.Cfg, hosts.ShortDir(m.c.rt.RuntimeMeta.Instance(), m.c.rt.RuntimeMeta.Isolated()), host, socket)
}

func openCallTunnel(ctx context.Context, ssh ports.SSHPort, cfg hosts.HostCfg, dir, host, socket string) (voicecall.MacTunnel, error) {
	if err := hosts.EnsurePrivateDir(dir); err != nil {
		return nil, err
	}
	sweepCallTunnels(dir)
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "call-"+hex.EncodeToString(id)+".sock")
	if len(path) > callMacSockMax || strings.Contains(socket, ":") {
		return nil, errors.New("the call socket's path cannot be forwarded")
	}
	master, err := ssh.StartMaster(ctx, host, callTunnelArgs(cfg, path, socket))
	if err != nil {
		return nil, err
	}
	return &macTunnel{path: path, master: master}, nil
}

func (m *macHosts) sweepTunnels() {
	sweepCallTunnels(hosts.ShortDir(m.c.rt.RuntimeMeta.Instance(), m.c.rt.RuntimeMeta.Isolated()))
}

func sweepCallTunnels(dir string) {
	left, _ := filepath.Glob(filepath.Join(dir, "call-*.sock"))
	if len(left) == 0 {
		return
	}
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", p.Name(), "cmdline"))
		if err != nil || !isCallTunnel(strings.Split(string(raw), "\x00"), left) {
			continue
		}
		if proc, err := os.FindProcess(pid); err == nil {
			slog.Info("voice call: stopping a call tunnel left by an earlier daemon", "pid", pid)
			_ = proc.Kill()
		}
	}
	for _, sock := range left {
		_ = os.Remove(sock)
	}
}

func isCallTunnel(args, sockets []string) bool {
	if len(args) == 0 || filepath.Base(args[0]) != "ssh" {
		return false
	}
	for i, a := range args[:len(args)-1] {
		if a != "-L" {
			continue
		}
		for _, sock := range sockets {
			if strings.HasPrefix(args[i+1], sock+":") {
				return true
			}
		}
	}
	return false
}

func callTunnelArgs(cfg hosts.HostCfg, local, remote string) []string {
	args := []string{
		"-N", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes", "-o", "StreamLocalBindMask=" + callMacMask,
	}
	return append(append(args, hosts.SSHArgs(cfg)...), "-L", local+":"+remote, cfg.SSH)
}

func (t *macTunnel) Dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, callMacForward)
	defer cancel()
	for {
		if _, err := os.Lstat(t.path); err == nil {
			return (&net.Dialer{}).DialContext(ctx, "unix", t.path)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.master.Done():
			return nil, errors.New("the ssh connection for the call ended")
		case <-time.After(callMacPoll):
		}
	}
}

func (t *macTunnel) Close() {
	t.once.Do(func() {
		t.master.Kill()
		_ = os.Remove(t.path)
	})
}

func (m *macHosts) toolState(ctx context.Context, bot db.Bot, fence ports.HostFence) voicecall.ToolState {
	home, err := m.c.hosts.auth.Home(ctx, fence)
	if err != nil {
		return voicecall.ToolsUnknown
	}
	env, ok := m.c.callHost.botEnv(bot, fence.HostID, home)
	if !ok {
		return voicecall.ToolsUnknown
	}
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = home
	}
	code, out, err := m.Exec(ctx, fence.HostID, voicecall.ToolStateScript(dir+"/.claude.json"), nil)
	if err != nil || code != 0 {
		return voicecall.ToolsUnknown
	}
	return voicecall.ToolStateOf(out)
}

func (m *macHosts) learn(ctx context.Context) (changed []string) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return nil
	}
	for _, h := range cfg.Hosts {
		if up, _ := m.Known(h.Name); !up {
			continue
		}
		fence, err := m.fence(ctx, h.Name)
		if err != nil {
			continue
		}
		m.mu.Lock()
		old, known := m.kernels[h.Name]
		m.mu.Unlock()
		if known && old.generation == fence.Generation {
			continue
		}
		code, out, err := m.Exec(ctx, h.Name, "uname -s", nil)
		if err != nil || code != 0 {
			continue
		}
		now := macKernel{generation: fence.Generation, mac: strings.TrimSpace(out) == callMacKernel}
		m.mu.Lock()
		if m.kernels == nil {
			m.kernels = map[string]macKernel{}
		}
		m.kernels[h.Name] = now
		m.mu.Unlock()
		if now.mac != old.mac {
			changed = append(changed, h.Name)
		}
	}
	return changed
}

func (c *core) watchCallMacs(ctx context.Context, hosts *macHosts, mac *voicecall.Mac) {
	t := time.NewTicker(callMacTick)
	defer t.Stop()
	hosts.sweepTunnels()
	for ctx.Err() == nil {
		mac.Recover(ctx)
		c.oldGuest(hosts).Remove(ctx)
		for _, host := range hosts.learn(ctx) {
			ids, err := events.Store{S: c.store}.LiveBotsOnHost(ctx, host)
			if err != nil {
				slog.Warn("voice call: the bots of a Mac could not be listed", "host", host, "error", err)
			}
			for _, id := range ids {
				botStatusEmitter{c}.EmitBotStatus(ctx, id)
			}
		}
		c.meetings.open(ctx)
		c.meetings.prepareName(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

type oldGuests struct{ *macHosts }

func (h oldGuests) CloseGuestPane(ctx context.Context, host, workspace string) error {
	return h.closeHidden(ctx, host, workspace, leftover.Label)
}

func (h oldGuests) SweepGuestPanes(ctx context.Context, host string) error {
	return h.sweepHidden(ctx, host, leftover.Label)
}

func (c *core) oldGuest(hosts *macHosts) leftover.Guest {
	return leftover.Guest{Dir: c.meetings.mac.Dir, Host: oldGuests{hosts}}
}

func spawnLegacyRestore(ctx context.Context, l *voicecall.Legacy) {
	go func() {
		defer gosafe.Recover("voice call legacy restore")
		l.Restore(ctx)
	}()
}
